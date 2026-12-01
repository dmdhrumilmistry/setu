import Foundation
import Observation
import UIKit

/// Owns the open terminals and carries them through the app's life.
///
/// What happens in the background (iOS does not let an app hold a network
/// connection open indefinitely once you leave it, and setu has no server
/// to wake it, so the work is split between the phone and the host):
///
/// 1. When you leave the app, every session tells its host it is in the
///    background; the host then holds the session for an hour after the
///    connection drops instead of ten minutes. The app asks iOS for
///    background time and stays connected while it lasts (around 30
///    seconds), so switching to another app for a moment never drops the
///    terminal.
/// 2. Just before that time runs out, the sessions close their connections
///    on purpose: the host learns at once that the phone is gone, and holds
///    the session. Its resume token is in the Keychain.
/// 3. Background app refresh (when iOS grants it) resumes each session for
///    a few seconds and closes it again. That restarts the host's hour, and
///    tells the app whether the command finished, which it can notify about.
/// 4. When you come back, or the network changes, sessions check their
///    connection at once and resume where they stopped; the host sends only
///    the output that was missed. If iOS terminated the app meanwhile, the
///    sessions are resumed from their kept tokens and the host replays its
///    screen.
///
/// The shared command runs on the computer throughout: nothing it does
/// depends on the phone being connected.
@MainActor
@Observable
final class SessionManager {
    /// Open terminals at once: each holds a screen and a WebRTC connection.
    nonisolated static let maxSessions = 8

    private(set) var controllers: [UUID: SessionController] = [:]
    private(set) var isBackground = false
    private(set) var deviceKeyError: String?
    @ObservationIgnored private(set) var deviceKey: DeviceKey?

    private let hosts: HostStore
    private let settings: Settings
    let notifier: Notifier
    private let tokens: Keychain
    private let keeper = BackgroundKeeper()
    private let network = NetworkMonitor()
    /// Full invite links with a one-time pairing code, for the next
    /// connection to that host only (never stored).
    @ObservationIgnored private var pairingLinks: [UUID: String] = [:]

    init(hosts: HostStore, settings: Settings, tokens: Keychain = Keychain(service: "setu.resume")) {
        self.hosts = hosts
        self.settings = settings
        self.tokens = tokens
        notifier = Notifier(settings: settings)
        loadDeviceKey()
        network.onChange = { [weak self] in self?.networkChanged() }
        network.start()
    }

    enum Failure: LocalizedError {
        case tooMany
        var errorDescription: String? {
            "Close one of the \(SessionManager.maxSessions) open terminals first."
        }
    }

    // MARK: Device key

    private func loadDeviceKey() {
        do {
            deviceKey = try DeviceKey.loadOrCreate()
            deviceKeyError = nil
        } catch {
            // Joining still works, but hosts cannot remember this phone.
            deviceKey = nil
            deviceKeyError = error.localizedDescription
        }
    }

    /// Replaces the device key: every host will treat this phone as new.
    func resetDeviceKey() throws {
        closeAll()
        try DeviceKey.reset()
        loadDeviceKey()
    }

    // MARK: Sessions

    func controller(for id: UUID) -> SessionController? { controllers[id] }

    func setPairingLink(_ link: String, for id: UUID) { pairingLinks[id] = link }

    /// The terminal for a host, connecting it if it is not open yet.
    @discardableResult
    func open(_ host: Host) throws -> SessionController {
        if let c = controllers[host.id] { return c }
        guard controllers.count < Self.maxSessions else { throw Failure.tooMany }
        let pairing = pairingLinks.removeValue(forKey: host.id)
        let token = pairing == nil ? ((try? tokens.get(host.id.uuidString)) ?? nil) : nil
        let c = try SessionController(host: host, link: pairing ?? host.link, resumeToken: token,
                                      settings: settings, manager: self)
        controllers[host.id] = c
        return c
    }

    /// Joins again after a session ended or failed.
    func retry(_ c: SessionController) {
        guard let host = hosts.host(c.hostID) else { return }
        c.retry(link: pairingLinks.removeValue(forKey: host.id) ?? host.link)
    }

    /// Disconnects a terminal for good.
    func close(_ id: UUID) {
        controllers.removeValue(forKey: id)?.close()
        storeToken(nil, for: id)
    }

    func closeAll() {
        for id in Array(controllers.keys) { close(id) }
    }

    /// Removes a saved computer and everything kept for it.
    func forget(_ id: UUID) {
        close(id)
        pairingLinks[id] = nil
        hosts.remove(id)
    }

    func rename(_ id: UUID, to name: String) {
        hosts.rename(id, to: name)
        if let h = hosts.host(id) { controllers[id]?.rename(h.name) }
    }

    /// Resumes the sessions iOS terminated the app in the middle of.
    func restore() {
        let kept = Set((try? tokens.accounts()) ?? [])
        for host in hosts.hosts where kept.contains(host.id.uuidString) && controllers[host.id] == nil {
            _ = try? open(host)
        }
        // Tokens of hosts that no longer exist.
        for account in kept where hosts.hosts.allSatisfy({ $0.id.uuidString != account }) {
            try? tokens.delete(account)
        }
    }

    var hasKeptSessions: Bool { !((try? tokens.accounts()) ?? []).isEmpty }

    private var live: [SessionController] { controllers.values.filter { !$0.phase.isOver } }

    // MARK: Events from sessions

    func storeToken(_ token: Data?, for id: UUID) {
        if let token {
            try? tokens.set(token, for: id.uuidString)
        } else {
            try? tokens.delete(id.uuidString)
        }
    }

    func connected(_ c: SessionController, _ r: ReadyInfo) {
        guard var h = hosts.host(c.hostID) else { return }
        h.hostName = r.hostName
        h.command = r.command
        h.viewOnly = r.viewOnly
        h.lastConnectedAt = Date()
        try? hosts.save(h)
    }

    func sessionOver(_ c: SessionController) {
        guard c.phase == .failed, isBackground || !c.isVisible else { return }
        notifier.post(host: c.hostID, title: c.name, body: "The session ended: \(c.message)")
    }

    func commandExited(_ c: SessionController, code: Int) {
        guard isBackground || !c.isVisible else { return }
        let how = code == 0 ? "finished" : "exited with code \(code)"
        notifier.post(host: c.hostID, title: c.name, body: "The command \(how).")
    }

    func bell(_ c: SessionController) {
        notifier.post(host: c.hostID, title: c.name, body: "The terminal rang its bell.")
    }

    func needsAttention(_ c: SessionController, _ message: String) {
        guard isBackground else { return }
        notifier.post(host: c.hostID, title: c.name, body: message)
    }

    // MARK: App lifecycle

    func enterBackground() {
        guard !isBackground else { return }
        isBackground = true
        let sessions = live
        guard !sessions.isEmpty else { return }
        for c in sessions { c.setBackground(true) }
        keeper.begin { [weak self] in self?.suspendAll() }
        BackgroundRefresh.schedule()
    }

    func enterForeground() {
        guard isBackground else { return }
        isBackground = false
        keeper.end()
        for c in live {
            c.setBackground(false)
            c.kick()
        }
    }

    func suspendAll() {
        for c in live { c.suspend() }
    }

    private func networkChanged() {
        // Suspended in the background, sessions wait for the app to return.
        guard !isBackground || keeper.isActive else { return }
        for c in live { c.kick() }
    }

    /// Background app refresh: resume every kept session briefly, so the
    /// host keeps holding it and the app learns whether a command finished,
    /// then pause them again. done(true) when every session got through.
    /// Returns a function that stops early (the refresh time ran out).
    func refresh(done: @escaping @MainActor (Bool) -> Void) -> @MainActor () -> Void {
        restore()
        let targets = live
        guard !targets.isEmpty else {
            done(true)
            return {}
        }
        for c in targets {
            c.setBackground(true)
            c.kick()
        }
        var finished = false
        let start = Date()
        let finish = { [weak self] (ok: Bool) in
            guard !finished else { return }
            finished = true
            guard let self, self.isBackground else { return done(ok) }
            self.suspendAll()
            // A moment for the connections to close cleanly.
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) { done(ok) }
        }
        func poll() {
            guard !finished else { return }
            let settled = targets.allSatisfy { $0.phase == .connected || $0.phase.isOver || $0.prompt != nil }
            let elapsed = Date().timeIntervalSince(start)
            // Once connected, a few seconds for the output the phone missed.
            if (settled && elapsed > 4) || elapsed > 22 {
                finish(settled)
                return
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { MainActor.assumeIsolated { poll() } }
        }
        poll()
        return { finish(false) }
    }
}
