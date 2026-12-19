import Foundation
import Observation
import Setukit
import SwiftTerm
import UIKit

/// Where a session stands, from the Go core's Setukit state.
enum SessionPhase: Equatable {
    case connecting, connected, reconnecting, suspended, offline, ended, failed

    init(_ state: Int) {
        switch Int64(state) {
        case SetukitStateConnected: self = .connected
        case SetukitStateReconnecting: self = .reconnecting
        case SetukitStateSuspended: self = .suspended
        case SetukitStateOffline: self = .offline
        case SetukitStateEnded: self = .ended
        case SetukitStateFailed: self = .failed
        default: self = .connecting
        }
    }

    /// The session is over: nothing more will happen on its own.
    var isOver: Bool { self == .ended || self == .failed }

    var label: String {
        switch self {
        case .connecting: return "Connecting"
        case .connected: return "Connected"
        case .reconnecting: return "Reconnecting"
        case .suspended: return "Paused"
        case .offline: return "Offline"
        case .ended: return "Ended"
        case .failed: return "Failed"
        }
    }
}

struct SecretPrompt: Identifiable, Equatable {
    let id = UUID()
    let isPairing: Bool
    let message: String
}

/// One open terminal: its screen and the Go session behind it. The screen
/// (SwiftTerm's view) lives here, not in a SwiftUI view, so leaving the
/// terminal screen or putting the app in the background loses nothing, and
/// output that arrives meanwhile is drawn when you come back.
@MainActor
@Observable
final class SessionController {
    let hostID: UUID
    private(set) var name: String
    private(set) var phase: SessionPhase = .connecting
    private(set) var message = ""
    private(set) var ready: ReadyInfo?
    private(set) var title = ""
    private(set) var exitCode: Int?
    /// A short message to show briefly (cleared by the view).
    var notice: String?
    /// A password or pairing code the host asks for.
    var prompt: SecretPrompt?
    private(set) var hasUnseenOutput = false

    let terminal: TerminalView
    @ObservationIgnored private var session: SetukitSession?
    /// One per Go session: detached when that session is closed or replaced,
    /// so events it had already queued (a resume token, a state) are dropped
    /// instead of reviving a session the user disconnected.
    @ObservationIgnored private var listener: ListenerBridge?
    private let termDelegate = TerminalBridge()
    @ObservationIgnored private weak var manager: SessionManager?
    private let settings: Settings
    @ObservationIgnored private var lastBellAlert = Date.distantPast
    @ObservationIgnored var isVisible = false
    /// The remote desktop view, made when the share turns out to be one. It
    /// outlives the screen, like the terminal.
    @ObservationIgnored private(set) lazy var desktop = DesktopWebView(controller: self)
    @ObservationIgnored private var desktopMade = false
    /// The host's last "screen" message: a desktop view that starts later needs it first.
    @ObservationIgnored private var lastScreen: String?

    init(host: Host, link: String, resumeToken: Data?, settings: Settings, manager: SessionManager) throws {
        hostID = host.id
        name = host.name
        self.settings = settings
        self.manager = manager
        terminal = TerminalView(frame: CGRect(x: 0, y: 0, width: 390, height: 640),
                                font: Self.font(settings.fontSize))
        let t = terminal.getTerminal()
        t.options.scrollback = 5000
        // The host decides what images it sends: keep their memory small.
        t.options.kittyImageCacheLimitBytes = 16 * 1024 * 1024
        t.resetToInitialState() // applies the options
        terminal.nativeBackgroundColor = UIColor(red: 0x0b / 255, green: 0x0e / 255, blue: 0x14 / 255, alpha: 1)
        terminal.nativeForegroundColor = UIColor(red: 0xd8 / 255, green: 0xde / 255, blue: 0xe9 / 255, alpha: 1)
        terminal.keyboardAppearance = .dark
        terminal.optionAsMetaKey = true
        termDelegate.controller = self
        terminal.terminalDelegate = termDelegate
        try start(link: link, resumeToken: resumeToken)
    }

    /// PostScript name of the bundled Nerd Font symbols (UIAppFonts).
    nonisolated static let symbolsFont = "SymbolsNFM"

    /// The system monospace font, falling back to the bundled Nerd Font
    /// symbols for what shell prompts (starship, powerlevel10k) draw from the
    /// private use area, which no system font has: without it they are boxes.
    nonisolated static func font(_ size: Double) -> UIFont {
        let base = UIFont.monospacedSystemFont(ofSize: CGFloat(size), weight: .regular)
        let symbols = UIFontDescriptor(fontAttributes: [.name: symbolsFont])
        let descriptor = base.fontDescriptor.addingAttributes([.cascadeList: [symbols]])
        return UIFont(descriptor: descriptor, size: CGFloat(size))
    }

    private func start(link: String, resumeToken: Data?) throws {
        listener?.controller = nil
        let l = ListenerBridge()
        l.controller = self
        listener = l
        var error: NSError?
        let s = SetukitNewSession(link, DeviceInfo.config(resumeToken: resumeToken), manager?.deviceKey, l, &error)
        if let error { throw error }
        guard let s else { throw CocoaError(.featureUnsupported) }
        session = s
        phase = resumeToken == nil ? .connecting : .reconnecting
        message = ""
        exitCode = nil
        s.resize(terminal.getTerminal().cols, rows: terminal.getTerminal().rows)
        s.setBackground(manager?.isBackground ?? false)
        s.start()
    }

    /// Joins again after the session failed or ended.
    func retry(link: String) {
        listener?.controller = nil
        session?.close()
        session = nil
        prompt = nil
        terminal.getTerminal().resetToInitialState()
        do {
            try start(link: link, resumeToken: nil)
        } catch {
            phase = .failed
            message = error.localizedDescription
        }
    }

    func rename(_ newName: String) { name = newName }

    // MARK: Lifecycle (from SessionManager)

    func setBackground(_ background: Bool) { session?.setBackground(background) }
    func suspend() { session?.suspend() }
    func kick() { session?.kick() }

    /// Ends the session for good.
    func close() {
        listener?.controller = nil
        session?.close()
        session = nil
        prompt = nil
    }

    func markSeen() { hasUnseenOutput = false }

    func setFontSize(_ size: Double) {
        terminal.font = Self.font(size)
    }

    // MARK: Prompts

    func answer(_ secret: String) {
        prompt = nil
        session?.submitSecret(secret)
    }

    func cancelPrompt() {
        prompt = nil
        session?.cancelPrompt()
    }

    // MARK: Events from the Go core (main thread)

    func handleState(_ state: Int, _ msg: String) {
        phase = SessionPhase(state)
        message = msg
        // The core asks for secrets only while connecting: a prompt left
        // open (the attempt was cancelled by Suspend) is stale.
        if phase != .connecting && phase != .reconnecting { prompt = nil }
        if phase.isOver { manager?.sessionOver(self) }
    }

    func handleReady(_ r: ReadyInfo) {
        let reconnected = ready != nil
        ready = r
        if r.desktop {
            desktopMade = true
            if reconnected { desktop.reconnected() }
        }
        prompt = nil
        manager?.connected(self, r)
    }

    func handleOutput(_ bytes: [UInt8]) {
        terminal.feed(byteArray: bytes[...])
        if !isVisible { hasUnseenOutput = true }
    }

    func handleClear() {
        terminal.getTerminal().resetToInitialState()
    }

    func handlePrompt(_ kind: Int, _ msg: String) {
        prompt = SecretPrompt(isPairing: Int64(kind) == SetukitPromptPairing, message: msg)
        manager?.needsAttention(self, "\(name) is asking for a \(prompt!.isPairing ? "pairing code" : "password").")
    }

    func handleResumeToken(_ token: Data?) { manager?.storeToken(token, for: hostID) }

    func handleExit(_ code: Int) {
        exitCode = code
        manager?.commandExited(self, code: code)
    }

    func handleNotice(_ msg: String) { notice = msg }

    // MARK: Remote desktop (main thread)

    func handleScreen(_ data: Data) {
        // Frames that no view shows are not acknowledged: the host waits,
        // and repaints everything when a view attaches (desktopAttached).
        guard desktopMade, desktop.isShowing else {
            if !isVisible { hasUnseenOutput = true }
            return
        }
        desktop.screen(data)
    }

    func handleSound(_ data: Data) {
        if desktopMade, desktop.isShowing { desktop.sound(data) }
    }

    func handleControl(_ json: String) {
        if json.contains("\"t\":\"screen\"") { lastScreen = json }
        if desktopMade, desktop.isShowing { desktop.control(json) }
    }

    /// The desktop viewer started: give it the screen layout, then ask the
    /// host for the whole screen.
    func desktopAttached() {
        if let s = lastScreen { desktop.control(s) }
        session?.refreshScreen()
    }

    /// A control frame from the desktop viewer; the core sends only desktop messages.
    func sendControl(_ json: String) {
        try? session?.sendControl(json)
    }

    // MARK: Terminal events (main thread)

    func send(_ data: Data) {
        guard let session, ready?.viewOnly == false else { return }
        do {
            try session.write(data)
        } catch {
            // Not connected: keystrokes are not queued, so the user sees they
            // did not land rather than having them typed later by surprise.
            UINotificationFeedbackGenerator().notificationOccurred(.warning)
        }
    }

    func resized(cols: Int, rows: Int) { session?.resize(cols, rows: rows) }

    func titleChanged(_ t: String) { title = String(t.prefix(80)) }

    func bell() {
        if isVisible && manager?.isBackground == false {
            UIImpactFeedbackGenerator(style: .light).impactOccurred()
            return
        }
        // At most one alert a minute per terminal: a bell in a loop must not
        // flood the lock screen.
        guard Date().timeIntervalSince(lastBellAlert) > 60 else { return }
        lastBellAlert = Date()
        manager?.bell(self)
    }

    /// Text the remote program put on the clipboard (OSC 52).
    func hostClipboard(_ content: Data) {
        guard settings.allowHostClipboard, let text = String(data: content, encoding: .utf8), !text.isEmpty else { return }
        // This phone only (no Universal Clipboard), and gone after two minutes.
        UIPasteboard.general.setItems([[UIPasteboard.typeAutomatic: text]],
                                      options: [.localOnly: true, .expirationDate: Date().addingTimeInterval(120)])
        notice = "The host copied text to the clipboard"
    }

    func openLink(_ link: String) {
        // Only web links, and only when the user tapped one.
        guard let url = URL(string: link), let scheme = url.scheme?.lowercased(), scheme == "https" || scheme == "http" else { return }
        UIApplication.shared.open(url)
    }

    /// Pastes the clipboard into the terminal (the user pressed Paste).
    func paste() {
        guard let text = UIPasteboard.general.string, !text.isEmpty else { return }
        // Bracketed paste when the program asked for it, so a shell does not
        // run pasted lines one by one.
        let bracketed = terminal.getTerminal().bracketedPasteMode
        var data = Data()
        if bracketed { data.append(contentsOf: [0x1b, 0x5b, 0x32, 0x30, 0x30, 0x7e]) } // ESC[200~
        data.append(Data(text.utf8))
        if bracketed { data.append(contentsOf: [0x1b, 0x5b, 0x32, 0x30, 0x31, 0x7e]) } // ESC[201~
        send(data)
    }
}
