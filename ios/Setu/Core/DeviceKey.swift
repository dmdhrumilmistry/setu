import CryptoKit
import Foundation
import Security
import Setukit

/// This phone's device key: hosts remember a device by it, so a phone that
/// proved a share's password (or a pairing code) once joins without it
/// afterwards, and `setu share --trust-device` can approve it by its
/// fingerprint.
///
/// The private key is created inside the Secure Enclave and cannot leave
/// it: the Keychain holds only an opaque handle that works on this phone's
/// enclave alone. It signs one connection's transcript at a time (the Go
/// core builds the transcript and checks every signature before sending
/// it). The simulator has no enclave, so there a software key, kept in the
/// Keychain, stands in.
final class DeviceKey: NSObject, SetukitSignerProtocol {
    private enum Backing {
        case enclave(SecureEnclave.P256.Signing.PrivateKey)
        case software(P256.Signing.PrivateKey)
    }

    private let backing: Backing
    /// The 65-byte uncompressed public key.
    let publicKeyData: Data

    /// Whether the key lives in the Secure Enclave.
    var isHardwareBacked: Bool {
        if case .enclave = backing { return true }
        return false
    }

    /// How hosts name this device, e.g. "3f2a-91c0-77de-0b4e-a1c9".
    var fingerprint: String {
        SetukitDeviceFingerprint(publicKeyData, nil)
    }

    private init(_ backing: Backing) {
        self.backing = backing
        switch backing {
        case .enclave(let k): publicKeyData = k.publicKey.x963Representation
        case .software(let k): publicKeyData = k.publicKey.x963Representation
        }
    }

    private static let account = "device-key"
    // One tag byte says what the rest of the Keychain item is.
    private static let tagEnclave: UInt8 = 1
    private static let tagSoftware: UInt8 = 2

    static func loadOrCreate(keychain: Keychain = Keychain(service: "setu.device")) throws -> DeviceKey {
        if let stored = try keychain.get(account), let tag = stored.first {
            let body = stored.dropFirst()
            switch tag {
            case tagEnclave where SecureEnclave.isAvailable:
                return DeviceKey(.enclave(try SecureEnclave.P256.Signing.PrivateKey(dataRepresentation: body)))
            case tagSoftware:
                return DeviceKey(.software(try P256.Signing.PrivateKey(rawRepresentation: body)))
            default:
                break // unusable here (restored onto another device): make a new one
            }
        }
        let key: DeviceKey
        var item = Data()
        if SecureEnclave.isAvailable {
            var error: Unmanaged<CFError>?
            guard let access = SecAccessControlCreateWithFlags(
                nil, kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly, .privateKeyUsage, &error
            ) else {
                throw error!.takeRetainedValue() as Error
            }
            let k = try SecureEnclave.P256.Signing.PrivateKey(accessControl: access)
            item.append(tagEnclave)
            item.append(k.dataRepresentation)
            key = DeviceKey(.enclave(k))
        } else {
            let k = P256.Signing.PrivateKey()
            item.append(tagSoftware)
            item.append(k.rawRepresentation)
            key = DeviceKey(.software(k))
        }
        try keychain.set(item, for: account)
        return key
    }

    /// Forgets the key: hosts will treat this phone as a new device.
    static func reset(keychain: Keychain = Keychain(service: "setu.device")) throws {
        try keychain.delete(account)
    }

    // MARK: SetukitSignerProtocol (called by the Go core, on its threads)

    func publicKey() -> Data? { publicKeyData }

    func signTranscript(_ transcript: Data?) throws -> Data {
        guard let transcript else { throw CocoaError(.coderInvalidValue) }
        // CryptoKit hashes with SHA-256; rawRepresentation is r||s (P1363),
        // the format the protocol uses (WebCrypto's).
        switch backing {
        case .enclave(let k): return try k.signature(for: transcript).rawRepresentation
        case .software(let k): return try k.signature(for: transcript).rawRepresentation
        }
    }
}
