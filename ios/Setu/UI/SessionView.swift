import SwiftTerm
import SwiftUI
import UIKit

/// A terminal, full screen.
struct SessionView: View {
    @Bindable var controller: SessionController
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var showInfo = false

    private var isDesktop: Bool { controller.ready?.desktop == true }

    var body: some View {
        Group {
            if isDesktop {
                DesktopContainer(view: controller.desktop)
                    .onAppear { controller.desktop.show() }
                    .onDisappear { controller.desktop.hide() }
            } else {
                TerminalContainer(controller: controller)
            }
        }
            .background(Color.terminalBackground)
            .overlay(alignment: .top) { banner }
            .overlay { if controller.phase.isOver { EndedCard(controller: controller, onClose: closeSession) } }
            .navigationBarTitleDisplayMode(.inline)
            .toolbarBackground(Color.terminalBackground, for: .navigationBar)
            .toolbar {
                ToolbarItem(placement: .principal) {
                    VStack(spacing: 1) {
                        Text(controller.name).font(.subheadline.weight(.semibold)).lineLimit(1)
                        StatusBadge(phase: controller.phase)
                    }
                }
                ToolbarItem(placement: .topBarTrailing) { menu }
            }
            .sheet(item: $controller.prompt) { prompt in
                PromptSheet(prompt: prompt, hostName: controller.name,
                            onSubmit: { controller.answer($0) },
                            onCancel: { controller.cancelPrompt() })
            }
            .sheet(isPresented: $showInfo) {
                SessionInfoView(controller: controller, deviceFingerprint: model.sessions.deviceKey?.fingerprint)
            }
            .onAppear {
                controller.isVisible = true
                controller.markSeen()
                UIApplication.shared.isIdleTimerDisabled = model.settings.keepAwake
            }
            .onDisappear {
                controller.isVisible = false
                UIApplication.shared.isIdleTimerDisabled = false
            }
            .onChange(of: model.settings.fontSize) { _, size in controller.setFontSize(size) }
            .task(id: controller.notice) {
                // Notices are brief.
                guard controller.notice != nil else { return }
                try? await Task.sleep(for: .seconds(3))
                controller.notice = nil
            }
    }

    @ViewBuilder
    private var banner: some View {
        if let notice = controller.notice {
            BannerText(text: notice, icon: "info.circle")
        } else if controller.prompt == nil {
            switch controller.phase {
            case .connecting, .reconnecting:
                BannerText(text: controller.message.isEmpty ? controller.phase.label : capitalized(controller.message), progress: true)
            case .suspended:
                BannerText(text: "Paused while setu was in the background", icon: "pause.circle")
            case .offline:
                Button { controller.kick() } label: {
                    BannerText(text: "Cannot reach the computer. Tap to try again.", icon: "wifi.exclamationmark")
                }
                .buttonStyle(.plain)
            default:
                EmptyView()
            }
        }
    }

    private var menu: some View {
        Menu {
            if !isDesktop {
                Button { controller.paste() } label: { Label("Paste", systemImage: "doc.on.clipboard") }
                    .disabled(controller.phase != .connected || controller.ready?.viewOnly != false)
            }
            Button { showInfo = true } label: { Label("Connection details", systemImage: "info.circle") }
            if !isDesktop {
                Section("Text size") {
                    Button { change(font: +1) } label: { Label("Larger", systemImage: "textformat.size.larger") }
                    Button { change(font: -1) } label: { Label("Smaller", systemImage: "textformat.size.smaller") }
                }
            }
            Button(role: .destructive, action: closeSession) { Label("Disconnect", systemImage: "xmark.circle") }
        } label: {
            Image(systemName: "ellipsis.circle").accessibilityLabel("More")
        }
    }

    private func change(font delta: Double) {
        let s = model.settings
        s.fontSize = min(max(s.fontSize + delta, Settings.fontSizes.lowerBound), Settings.fontSizes.upperBound)
    }

    private func closeSession() {
        model.sessions.close(controller.hostID)
        dismiss()
    }

    private func capitalized(_ s: String) -> String { s.prefix(1).uppercased() + s.dropFirst() }
}

private struct BannerText: View {
    let text: String
    var icon: String? = nil
    var progress = false

    var body: some View {
        HStack(spacing: 8) {
            if progress { ProgressView().controlSize(.small) }
            if let icon { Image(systemName: icon) }
            Text(text).font(.footnote.weight(.medium)).lineLimit(2)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
        .background(.ultraThinMaterial, in: Capsule())
        .padding(.top, 8)
        .transition(.move(edge: .top).combined(with: .opacity))
        .accessibilityElement(children: .combine)
    }
}

/// Shown over the terminal once the session is over.
private struct EndedCard: View {
    let controller: SessionController
    let onClose: () -> Void
    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(spacing: 14) {
            Image(systemName: controller.phase == .failed ? "exclamationmark.triangle" : "checkmark.circle")
                .font(.largeTitle)
                .foregroundStyle(controller.phase == .failed ? Color.statusError : Color.statusOK)
            Text(title).font(.headline)
            if !controller.message.isEmpty {
                Text(controller.message).font(.footnote).foregroundStyle(.secondary).multilineTextAlignment(.center)
            }
            HStack {
                Button("Close", action: onClose).buttonStyle(.bordered)
                Button("Connect again") { model.sessions.retry(controller) }.buttonStyle(.borderedProminent)
            }
        }
        .padding(24)
        .frame(maxWidth: 340)
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 18))
        .padding()
    }

    private var title: String {
        if controller.phase == .failed { return "Could not connect" }
        if let code = controller.exitCode { return code == 0 ? "The command finished" : "The command exited with code \(code)" }
        return "The session ended"
    }
}

/// Hosts the controller's terminal view. The view itself outlives this
/// screen, so it is moved in and out rather than created here.
struct TerminalContainer: UIViewRepresentable {
    let controller: SessionController

    func makeUIView(context: Context) -> TerminalHostView {
        let v = TerminalHostView()
        v.attach(controller.terminal, focus: controller.ready?.viewOnly != true)
        return v
    }

    func updateUIView(_ v: TerminalHostView, context: Context) {
        if v.terminal !== controller.terminal {
            v.attach(controller.terminal, focus: controller.ready?.viewOnly != true)
        }
    }

    static func dismantleUIView(_ v: TerminalHostView, coordinator: Void) {
        v.detach()
    }
}

final class TerminalHostView: UIView {
    private(set) weak var terminal: TerminalView?

    func attach(_ t: TerminalView, focus: Bool) {
        terminal?.removeFromSuperview()
        t.removeFromSuperview()
        t.frame = bounds
        t.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        addSubview(t)
        terminal = t
        if focus {
            DispatchQueue.main.async { _ = t.becomeFirstResponder() }
        }
    }

    func detach() {
        _ = terminal?.resignFirstResponder()
        terminal?.removeFromSuperview()
        terminal = nil
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        terminal?.frame = bounds
    }
}

/// Hosts the remote desktop's web view (DesktopWebView), which, like the
/// terminal, outlives this screen.
struct DesktopContainer: UIViewRepresentable {
    let view: DesktopWebView

    func makeUIView(context: Context) -> UIView {
        let host = UIView()
        attach(view.webView, to: host)
        return host
    }

    func updateUIView(_ host: UIView, context: Context) {
        if view.webView.superview !== host { attach(view.webView, to: host) }
    }

    static func dismantleUIView(_ host: UIView, coordinator: Void) {
        host.subviews.forEach { $0.removeFromSuperview() }
    }

    private func attach(_ web: UIView, to host: UIView) {
        web.removeFromSuperview()
        web.frame = host.bounds
        web.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        host.addSubview(web)
    }
}
