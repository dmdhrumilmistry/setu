import Foundation
import Setukit
import SwiftTerm

/// Receives the Go core's events, on Go's threads, and hands them to the
/// controller on the main thread in the order they came.
///
/// Output is throttled: at most a few batches wait for the main thread at
/// once, and the core's thread blocks until one is drawn. That pushes back
/// through the core and WebRTC to the host, so a program that prints
/// faster than the phone can draw never makes the app queue output without
/// bound.
final class ListenerBridge: NSObject, SetukitListenerProtocol {
    weak var controller: SessionController?
    private let inFlight = DispatchSemaphore(value: 4)

    private func onMain(_ f: @escaping @MainActor (SessionController) -> Void) {
        DispatchQueue.main.async { [weak self] in
            MainActor.assumeIsolated {
                if let c = self?.controller { f(c) }
            }
        }
    }

    func onOutput(_ data: Data?) {
        guard let data, !data.isEmpty else { return }
        let bytes = [UInt8](data) // a copy: data is only valid during this call
        inFlight.wait()
        DispatchQueue.main.async { [self] in
            MainActor.assumeIsolated {
                controller?.handleOutput(bytes)
            }
            inFlight.signal()
        }
    }

    func onState(_ state: Int, message: String?) {
        let m = message ?? ""
        onMain { $0.handleState(state, m) }
    }

    func onReady(_ info: SetukitReady?) {
        guard let info else { return }
        let r = ReadyInfo(info)
        onMain { $0.handleReady(r) }
    }

    func onClear() { onMain { $0.handleClear() } }

    func onPrompt(_ kind: Int, message: String?) {
        let m = message ?? ""
        onMain { $0.handlePrompt(kind, m) }
    }

    func onResumeToken(_ token: Data?) {
        let t = token.flatMap { $0.isEmpty ? nil : Data($0) }
        onMain { $0.handleResumeToken(t) }
    }

    func onExit(_ code: Int) { onMain { $0.handleExit(code) } }

    func onNotice(_ message: String?) {
        let m = message ?? ""
        onMain { $0.handleNotice(m) }
    }

    // Remote desktop: frames are acknowledged by the viewer, so the host
    // never sends faster than the page draws.
    func onScreen(_ data: Data?) {
        guard let data, !data.isEmpty else { return }
        let copy = Data(data)
        onMain { $0.handleScreen(copy) }
    }

    func onSound(_ data: Data?) {
        guard let data, !data.isEmpty else { return }
        let copy = Data(data)
        onMain { $0.handleSound(copy) }
    }

    func onControl(_ message: String?) {
        guard let message else { return }
        onMain { $0.handleControl(message) }
    }

    func onLog(_ message: String?) {
        #if DEBUG
        print("[setu] \(message ?? "")")
        #endif
    }
}

/// SwiftTerm's delegate. UIKit calls it on the main thread.
final class TerminalBridge: NSObject, TerminalViewDelegate {
    weak var controller: SessionController?

    private func on(_ f: @MainActor (SessionController) -> Void) {
        MainActor.assumeIsolated {
            if let c = controller { f(c) }
        }
    }

    func send(source: TerminalView, data: ArraySlice<UInt8>) {
        let bytes = Data(data)
        on { $0.send(bytes) }
    }

    func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) {
        on { $0.resized(cols: newCols, rows: newRows) }
    }

    func setTerminalTitle(source: TerminalView, title: String) {
        on { $0.titleChanged(title) }
    }

    func bell(source: TerminalView) {
        on { $0.bell() }
    }

    func clipboardCopy(source: TerminalView, content: Data) {
        on { $0.hostClipboard(content) }
    }

    // The host never reads this phone's clipboard.
    func clipboardRead(source: TerminalView) -> Data? { nil }

    func requestOpenLink(source: TerminalView, link: String, params: [String: String]) {
        on { $0.openLink(link) }
    }

    func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {}
    func scrolled(source: TerminalView, position: Double) {}
    func iTermContent(source: TerminalView, content: ArraySlice<UInt8>) {}
    func rangeChanged(source: TerminalView, startY: Int, endY: Int) {}
}

/// A live connection's details (Setukit Ready, copied off the Go object).
struct ReadyInfo: Equatable {
    var role: String
    var viewOnly: Bool
    var command: String
    var hostName: String
    var verification: String
    var auth: String
    var approval: String
    var resumed: Bool
    var resumable: Bool
    /// A remote desktop share, not a terminal.
    var desktop: Bool
    var hostOS: String
    var audio: Bool

    init(_ r: SetukitReady) {
        role = r.role
        viewOnly = r.viewOnly
        command = r.command
        hostName = r.host
        verification = r.verification
        auth = r.auth
        approval = r.approval
        resumed = r.resumed
        resumable = r.resumable
        desktop = r.desktop
        hostOS = r.hostOS
        audio = r.audio
    }

    var authDescription: String {
        switch auth {
        case "device": return "This device is remembered by the host"
        case "pairing": return "Paired with a one-time code"
        case "password": return "Signed in with the password"
        case "none": return "No password set"
        default: return auth
        }
    }
}
