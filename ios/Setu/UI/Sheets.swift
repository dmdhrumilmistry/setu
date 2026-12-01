import SwiftUI
import UIKit

/// Asks for the share's password or a pairing code.
struct PromptSheet: View {
    let prompt: SecretPrompt
    let hostName: String
    let onSubmit: (String) -> Void
    let onCancel: () -> Void
    @State private var secret = ""
    @FocusState private var focused: Bool
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    SecureField(prompt.isPairing ? "Pairing code" : "Password", text: $secret)
                        .textContentType(prompt.isPairing ? .oneTimeCode : .password)
                        .textInputAutocapitalization(prompt.isPairing ? .characters : .never)
                        .autocorrectionDisabled()
                        .submitLabel(.join)
                        .focused($focused)
                        .onSubmit(submit)
                } header: {
                    Text(hostName)
                } footer: {
                    Text(explanation)
                }
            }
            .navigationTitle(prompt.isPairing ? "Pair this phone" : "Password")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") {
                        onCancel()
                        dismiss()
                    }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Join", action: submit).disabled(secret.isEmpty)
                }
            }
            .onAppear { focused = true }
        }
        .presentationDetents([.medium])
        .interactiveDismissDisabled()
    }

    private var explanation: String {
        if prompt.isPairing {
            return "This computer admits only devices it knows. Run `setu service pair` on it for a one-time code. Afterwards this phone joins without one."
        }
        return "The password of this share. A computer that remembers devices will not ask this phone again."
    }

    private func submit() {
        guard !secret.isEmpty else { return }
        let s = secret
        secret = ""
        onSubmit(s)
        dismiss()
    }
}

/// What the app knows about a connection.
struct SessionInfoView: View {
    let controller: SessionController
    let deviceFingerprint: String?
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                if let r = controller.ready {
                    Section {
                        Text(r.verification)
                            .font(.system(.title, design: .monospaced).weight(.semibold))
                            .frame(maxWidth: .infinity)
                            .textSelection(.enabled)
                            .accessibilityLabel("Verification code \(r.verification)")
                    } header: {
                        Text("Verification code")
                    } footer: {
                        Text("`setu share` shows the same code on the computer for this connection. If the codes differ, someone is in the middle: disconnect.")
                    }
                    Section("Session") {
                        LabeledContent("Computer", value: r.hostName)
                        LabeledContent("Command", value: r.command)
                        LabeledContent("Access", value: r.viewOnly ? "View only" : "Control")
                        LabeledContent("Signed in", value: r.authDescription)
                        if r.approval == "trusted" {
                            LabeledContent("Approval", value: "Automatic (trusted device)")
                        }
                        LabeledContent("Survives disconnects", value: r.resumable ? "Yes" : "No (older host)")
                    }
                } else {
                    Section { Text("Not connected yet.").foregroundStyle(.secondary) }
                }
                if let fp = deviceFingerprint {
                    Section {
                        LabeledContent("Device key", value: fp).font(.footnote.monospaced()).textSelection(.enabled)
                    } footer: {
                        Text("To approve this phone automatically: `setu share --trust-device \(fp)`")
                    }
                }
            }
            .navigationTitle("Connection")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
            }
        }
    }
}

/// Saves a new computer from an invite link.
struct AddHostView: View {
    var onAdded: (Host) -> Void
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var link = ""
    @State private var name = ""
    @State private var error: String?
    @State private var showScanner = false

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("https://…/#k=…", text: $link, axis: .vertical)
                        .lineLimit(2...4)
                        .font(.footnote.monospaced())
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .keyboardType(.URL)
                    HStack {
                        Button { showScanner = true } label: { Label("Scan QR code", systemImage: "qrcode.viewfinder") }
                            .buttonStyle(.borderless)
                        Spacer()
                        PasteButton(payloadType: String.self) { strings in
                            if let s = strings.first { link = s }
                        }
                        .buttonBorderShape(.capsule)
                        .labelStyle(.titleAndIcon)
                    }
                } header: {
                    Text("Invite link")
                } footer: {
                    Text("Run `setu share` on your computer (or `setu service link` for the always-on service) and scan the QR code it shows. The link is the key to that terminal: setu keeps it in this phone's Keychain only.")
                }
                Section("Name") {
                    TextField("e.g. Work laptop", text: $name)
                }
                if let error {
                    Section {
                        Label(error, systemImage: "exclamationmark.triangle").foregroundStyle(Color.statusError)
                    }
                }
            }
            .navigationTitle("Add computer")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Add", action: add).disabled(link.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }
            .sheet(isPresented: $showScanner) {
                QRScannerView { code in
                    showScanner = false
                    link = code
                    add()
                }
            }
            .onChange(of: link) { _, _ in error = nil }
        }
    }

    private func add() {
        do {
            let (host, pairing) = try model.hosts.add(link: link, name: name)
            if let pairing { model.sessions.setPairingLink(pairing, for: host.id) }
            dismiss()
            onAdded(host)
        } catch {
            self.error = error.localizedDescription
        }
    }
}
