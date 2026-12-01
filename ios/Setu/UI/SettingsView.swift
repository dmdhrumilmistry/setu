import Setukit
import SwiftUI
import UIKit

/// Preferences, this phone's device key, and how setu behaves in the background.
struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var confirmReset = false
    @State private var confirmRemoveAll = false
    @State private var resetError: String?

    var body: some View {
        @Bindable var settings = model.settings
        NavigationStack {
            Form {
                Section {
                    Toggle("Require Face ID", isOn: Binding(
                        get: { settings.requireUnlock },
                        set: { on in Task { await model.setRequireUnlock(on) } }
                    ))
                    .disabled(!model.canLock && !settings.requireUnlock)
                    Toggle("Let computers set the clipboard", isOn: $settings.allowHostClipboard)
                } header: {
                    Text("Privacy")
                } footer: {
                    Text(model.canLock
                         ? "Face ID (or your passcode) is asked when setu opens or comes back. Terminals are always hidden in the app switcher. Programs on the computer can put text on this phone's clipboard only if you allow it; the text stays on this phone and is cleared after two minutes."
                         : "Set a passcode on this phone to lock setu.")
                }

                Section {
                    Toggle("Alerts", isOn: Binding(
                        get: { settings.backgroundAlerts },
                        set: { on in
                            guard on else { settings.backgroundAlerts = false; return }
                            Task { settings.backgroundAlerts = await model.sessions.notifier.requestPermission() }
                        }
                    ))
                } header: {
                    Text("In the background")
                } footer: {
                    Text("Your command keeps running on the computer while you are away. setu stays connected for as long as iOS lets it (about half a minute), then asks the computer to hold the session for an hour and resumes it the moment you come back, without the output you missed getting lost. When iOS lets setu check in, it keeps the session held longer and, with alerts on, tells you when a command finishes or rings the terminal bell.")
                }

                Section("Terminal") {
                    Stepper(value: $settings.fontSize, in: Settings.fontSizes, step: 1) {
                        LabeledContent("Text size", value: "\(Int(settings.fontSize)) pt")
                    }
                    Toggle("Keep the screen on", isOn: $settings.keepAwake)
                }

                Section {
                    if let key = model.sessions.deviceKey {
                        LabeledContent("Fingerprint") {
                            Text(key.fingerprint).font(.footnote.monospaced()).textSelection(.enabled)
                        }
                        LabeledContent("Kept in", value: key.isHardwareBacked ? "Secure Enclave" : "Keychain")
                        Button("Copy fingerprint") { UIPasteboard.general.string = key.fingerprint }
                    } else {
                        Text(model.sessions.deviceKeyError ?? "No device key").foregroundStyle(Color.statusError)
                    }
                    Button("Make a new device key", role: .destructive) { confirmReset = true }
                    if let resetError { Text(resetError).foregroundStyle(Color.statusError) }
                } header: {
                    Text("This device")
                } footer: {
                    Text("Computers recognise this phone by its key, which never leaves the Secure Enclave. To approve this phone without asking: `setu share --trust-device <fingerprint>`.")
                }

                Section {
                    Button("Remove all computers", role: .destructive) { confirmRemoveAll = true }
                        .disabled(model.hosts.hosts.isEmpty)
                }

                Section("About") {
                    LabeledContent("Version", value: DeviceInfo.appVersion)
                    LabeledContent("Protocol", value: "\(SetukitProtocolVersion())")
                    if let docs = URL(string: "https://dmdhrumilmistry.github.io/setu/docs/ios.html") {
                        Link("How the app works", destination: docs)
                    }
                }
            }
            .navigationTitle("Settings")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } }
            }
            .confirmationDialog("Make a new device key?", isPresented: $confirmReset, titleVisibility: .visible) {
                Button("New device key", role: .destructive) {
                    do { try model.sessions.resetDeviceKey() } catch { resetError = error.localizedDescription }
                }
            } message: {
                Text("Open terminals disconnect, and every computer will treat this phone as new: you will need the password or a pairing code again.")
            }
            .confirmationDialog("Remove all computers?", isPresented: $confirmRemoveAll, titleVisibility: .visible) {
                Button("Remove all", role: .destructive) {
                    for h in model.hosts.hosts { model.sessions.forget(h.id) }
                }
            } message: {
                Text("This disconnects every terminal and deletes all invite links from this phone.")
            }
        }
    }
}
