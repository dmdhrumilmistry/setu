import SwiftUI

extension Color {
    /// The terminal background (the web client's --bg).
    static let terminalBackground = Color(red: 0x0b / 255, green: 0x0e / 255, blue: 0x14 / 255)
    static let statusOK = Color(red: 0x4a / 255, green: 0xde / 255, blue: 0x80 / 255)
    static let statusWarn = Color(red: 0xfb / 255, green: 0xbf / 255, blue: 0x24 / 255)
    static let statusError = Color(red: 0xf8 / 255, green: 0x71 / 255, blue: 0x71 / 255)
}

extension SessionPhase {
    var color: Color {
        switch self {
        case .connected: return .statusOK
        case .connecting, .reconnecting: return .statusWarn
        case .suspended, .offline, .ended: return .secondary
        case .failed: return .statusError
        }
    }
}

/// A dot and a word: how a session is doing.
struct StatusBadge: View {
    let phase: SessionPhase

    var body: some View {
        HStack(spacing: 5) {
            Circle().fill(phase.color).frame(width: 7, height: 7)
            Text(phase.label).font(.caption2.weight(.medium)).foregroundStyle(.secondary)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Status: \(phase.label)")
    }
}

/// Covers the app while it is not active, so the app switcher's snapshot
/// shows no terminal.
struct PrivacyShield: View {
    var body: some View {
        ZStack {
            Color.terminalBackground.ignoresSafeArea()
            Image(systemName: "terminal")
                .font(.system(size: 44, weight: .light))
                .foregroundStyle(.secondary)
        }
        .accessibilityHidden(true)
    }
}

struct LockView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        ZStack {
            Color.terminalBackground.ignoresSafeArea()
            VStack(spacing: 18) {
                Image(systemName: "lock.fill").font(.system(size: 40)).foregroundStyle(.tint)
                Text("setu is locked").font(.title3.weight(.semibold))
                Text("Your sessions stay connected while the app is locked.")
                    .font(.footnote).foregroundStyle(.secondary).multilineTextAlignment(.center)
                Button {
                    Task { await model.unlock() }
                } label: {
                    Label("Unlock", systemImage: "faceid").frame(minWidth: 160)
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
            }
            .padding(32)
        }
    }
}
