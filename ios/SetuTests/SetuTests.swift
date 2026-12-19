import CoreText
import CryptoKit
import Setukit
import UIKit
import XCTest
@testable import Setu

/// Each test uses its own Keychain service, removed afterwards, so tests
/// never touch the app's real items.
private func scratchKeychain(_ name: String = #function) -> Keychain {
    Keychain(service: "setu.tests.\(name).\(UUID().uuidString)")
}

final class KeychainTests: XCTestCase {
    func testRoundTrip() throws {
        let k = scratchKeychain()
        defer { try? k.deleteAll() }
        XCTAssertNil(try k.get("a"))
        try k.set(Data("one".utf8), for: "a")
        try k.set(Data("two".utf8), for: "a") // update, not a duplicate
        try k.set(Data("three".utf8), for: "b")
        XCTAssertEqual(try k.get("a"), Data("two".utf8))
        XCTAssertEqual(Set(try k.accounts()), ["a", "b"])
        try k.delete("a")
        XCTAssertNil(try k.get("a"))
        try k.delete("a") // deleting what is gone is fine
        try k.deleteAll()
        XCTAssertEqual(try k.accounts(), [])
    }
}

final class DeviceKeyTests: XCTestCase {
    func testSignsTheWayHostsVerify() throws {
        let k = scratchKeychain()
        defer { try? k.deleteAll() }
        let key = try DeviceKey.loadOrCreate(keychain: k)
        XCTAssertEqual(key.publicKeyData.count, 65)
        XCTAssertEqual(key.publicKeyData.first, 0x04) // uncompressed point

        let transcript = Data("setu/v1/device\nbm9uY2U=\naa\nbb".utf8)
        let sig = try key.signTranscript(transcript)
        XCTAssertEqual(sig.count, 64, "raw r||s, not DER")
        let pub = try P256.Signing.PublicKey(x963Representation: key.publicKeyData)
        XCTAssertTrue(pub.isValidSignature(try P256.Signing.ECDSASignature(rawRepresentation: sig), for: transcript))

        // The same key comes back next launch.
        let again = try DeviceKey.loadOrCreate(keychain: k)
        XCTAssertEqual(again.publicKeyData, key.publicKeyData)
        XCTAssertNotNil(key.fingerprint.range(of: #"^[0-9a-f]{4}(-[0-9a-f]{4}){4}$"#, options: .regularExpression))

        try DeviceKey.reset(keychain: k)
        XCTAssertNotEqual(try DeviceKey.loadOrCreate(keychain: k).publicKeyData, key.publicKeyData)
    }
}

final class HostStoreTests: XCTestCase {
    // A syntactically valid invite: 32 random bytes, base64url.
    private func invite(pairing: String? = nil) -> String {
        let secret = Data((0..<32).map { _ in UInt8.random(in: 0...255) })
            .base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
        var link = "https://dmdhrumilmistry.github.io/setu/#k=\(secret)&r=wss://relay.example"
        if let pairing { link += "&p=\(pairing)" }
        return link
    }

    func testAddKeepsNoPairingCode() throws {
        let k = scratchKeychain()
        defer { try? k.deleteAll() }
        let store = HostStore(keychain: k)
        let link = invite(pairing: "7K2M-QX9D-4HRT")
        let (host, pairing) = try store.add(link: link, name: " Laptop ")
        XCTAssertEqual(host.name, "Laptop")
        XCTAssertEqual(pairing, link, "the pairing link is handed back for the first connection")
        XCTAssertFalse(host.link.contains("p="), "a used-up pairing code must not be stored")

        // Saved in the Keychain, and found again.
        let reloaded = HostStore(keychain: k)
        XCTAssertEqual(reloaded.hosts.map(\.id), [host.id])
        XCTAssertEqual(reloaded.hosts.first?.link, host.link)
    }

    func testSameShareUpdatesInsteadOfDuplicating() throws {
        let k = scratchKeychain()
        defer { try? k.deleteAll() }
        let store = HostStore(keychain: k)
        let link = invite()
        let (a, _) = try store.add(link: link, name: "One")
        let (b, pairing) = try store.add(link: link, name: "Renamed")
        XCTAssertNil(pairing)
        XCTAssertEqual(a.id, b.id)
        XCTAssertEqual(store.hosts.count, 1)
        XCTAssertEqual(store.hosts.first?.name, "Renamed")
        store.remove(a.id)
        XCTAssertTrue(store.hosts.isEmpty)
        XCTAssertTrue(try k.accounts().isEmpty)
    }

    func testRejectsBadLinks() {
        let store = HostStore(keychain: scratchKeychain())
        for bad in ["", "hello", "https://example.org/#o=abc", "https://example.org/#k=short",
                    invite().replacingOccurrences(of: "wss://", with: "ws://")] {
            XCTAssertThrowsError(try store.add(link: bad, name: ""), "accepted \(bad)")
        }
        XCTAssertTrue(store.hosts.isEmpty)
    }
}

final class SettingsTests: XCTestCase {
    func testDefaultsAreSafe() {
        let suite = "setu.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let s = Settings(defaults: defaults)
        XCTAssertFalse(s.allowHostClipboard, "hosts must not write the clipboard unless allowed")
        XCTAssertFalse(s.backgroundAlerts)
        XCTAssertTrue(Settings.fontSizes.contains(s.fontSize))
        s.allowHostClipboard = true
        XCTAssertTrue(Settings(defaults: defaults).allowHostClipboard)
    }
}

final class TerminalFontTests: XCTestCase {
    /// Shell prompts' Nerd Font symbols come from the bundled font, not boxes.
    func testPromptSymbolsFallBackToTheBundledFont() {
        XCTAssertNotNil(UIFont(name: SessionController.symbolsFont, size: 13), "the symbols font is registered")
        let font = SessionController.font(13) as CTFont
        for symbol in ["\u{e0b0}", "\u{f07b}", "\u{e0a0}"] {
            let used = CTFontCreateForString(font, symbol as CFString, CFRange(location: 0, length: 1))
            XCTAssertEqual(CTFontCopyPostScriptName(used) as String, SessionController.symbolsFont, symbol)
        }
        let text = CTFontCreateForString(font, "a" as CFString, CFRange(location: 0, length: 1))
        XCTAssertNotEqual(CTFontCopyPostScriptName(text) as String, SessionController.symbolsFont, "text keeps the system font")
    }
}

final class CoreBindingTests: XCTestCase {
    func testStatesMap() {
        XCTAssertEqual(SessionPhase(Int(SetukitStateConnected)), .connected)
        XCTAssertEqual(SessionPhase(Int(SetukitStateSuspended)), .suspended)
        XCTAssertTrue(SessionPhase(Int(SetukitStateEnded)).isOver)
        XCTAssertTrue(SessionPhase(Int(SetukitStateFailed)).isOver)
        XCTAssertFalse(SessionPhase(Int(SetukitStateReconnecting)).isOver)
        XCTAssertGreaterThan(SetukitProtocolVersion(), 0)
    }
}
