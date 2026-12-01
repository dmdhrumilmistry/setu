import SwiftUI

/// The saved computers.
struct HostListView: View {
    @Environment(AppModel.self) private var model
    @State private var path: [UUID] = []
    @State private var showAdd = false
    @State private var showSettings = false
    @State private var renaming: Host?
    @State private var newName = ""
    @State private var forgetting: Host?

    var body: some View {
        NavigationStack(path: $path) {
            Group {
                if model.hosts.hosts.isEmpty {
                    empty
                } else {
                    list
                }
            }
            .navigationTitle("setu")
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button { showSettings = true } label: { Label("Settings", systemImage: "gearshape") }
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button { showAdd = true } label: { Label("Add computer", systemImage: "plus") }
                }
            }
            .navigationDestination(for: UUID.self) { id in
                SessionScreen(hostID: id)
            }
        }
        .sheet(isPresented: $showAdd) {
            AddHostView { host in path = [host.id] }
        }
        .sheet(isPresented: $showSettings) { SettingsView() }
        .alert("Rename", isPresented: Binding(get: { renaming != nil }, set: { if !$0 { renaming = nil } })) {
            TextField("Name", text: $newName)
            Button("Save") {
                if let h = renaming { model.sessions.rename(h.id, to: newName) }
                renaming = nil
            }
            Button("Cancel", role: .cancel) { renaming = nil }
        }
        .confirmationDialog("Remove \(forgetting?.name ?? "")?",
                            isPresented: Binding(get: { forgetting != nil }, set: { if !$0 { forgetting = nil } }),
                            titleVisibility: .visible) {
            Button("Remove", role: .destructive) {
                if let h = forgetting { model.sessions.forget(h.id) }
                forgetting = nil
            }
        } message: {
            Text("This disconnects it and deletes its invite link from this phone. The command keeps running on the computer.")
        }
        .onChange(of: model.openHostID) { _, id in
            guard let id, model.hosts.host(id) != nil else { return }
            path = [id]
            model.openHostID = nil
        }
    }

    private var empty: some View {
        ContentUnavailableView {
            Label("No computers yet", systemImage: "terminal")
        } description: {
            Text("On your computer, run `setu share` (or `setu service link` for the always-on service), then scan the QR code it shows.")
        } actions: {
            Button("Add a computer") { showAdd = true }
                .buttonStyle(.borderedProminent)
        }
    }

    private var list: some View {
        List {
            if let error = model.sessions.deviceKeyError {
                Label("No device key: hosts cannot remember this phone. \(error)", systemImage: "exclamationmark.triangle")
                    .font(.footnote).foregroundStyle(Color.statusWarn)
            }
            ForEach(model.hosts.hosts) { host in
                NavigationLink(value: host.id) {
                    HostRow(host: host, controller: model.sessions.controller(for: host.id))
                }
                .swipeActions(edge: .trailing) {
                    Button(role: .destructive) { forgetting = host } label: { Label("Remove", systemImage: "trash") }
                    if model.sessions.controller(for: host.id) != nil {
                        Button { model.sessions.close(host.id) } label: { Label("Disconnect", systemImage: "xmark.circle") }
                            .tint(.orange)
                    }
                }
                .contextMenu {
                    Button { newName = host.name; renaming = host } label: { Label("Rename", systemImage: "pencil") }
                    if model.sessions.controller(for: host.id) != nil {
                        Button { model.sessions.close(host.id) } label: { Label("Disconnect", systemImage: "xmark.circle") }
                    }
                    Button(role: .destructive) { forgetting = host } label: { Label("Remove", systemImage: "trash") }
                }
            }
        }
    }
}

struct HostRow: View {
    let host: Host
    let controller: SessionController?

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: host.viewOnly == true ? "eye" : "terminal")
                .font(.title3)
                .foregroundStyle(.tint)
                .frame(width: 32)
            VStack(alignment: .leading, spacing: 3) {
                Text(host.name).font(.body.weight(.medium))
                Text(subtitle).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if let controller {
                VStack(alignment: .trailing, spacing: 4) {
                    StatusBadge(phase: controller.phase)
                    if controller.hasUnseenOutput {
                        Text("new output").font(.caption2).foregroundStyle(.tint)
                    }
                }
            }
        }
        .padding(.vertical, 4)
    }

    private var subtitle: String {
        switch (host.hostName, host.command) {
        case let (h?, c?): return "\(h) · \(c)"
        case let (h?, nil): return h
        default: return "Not connected yet"
        }
    }
}

/// Opens (or reuses) a host's session and shows it.
struct SessionScreen: View {
    let hostID: UUID
    @Environment(AppModel.self) private var model
    @State private var controller: SessionController?
    @State private var error: String?

    var body: some View {
        Group {
            if let controller {
                SessionView(controller: controller)
            } else if let error {
                ContentUnavailableView("Cannot open this terminal", systemImage: "exclamationmark.triangle", description: Text(error))
            } else {
                ProgressView()
            }
        }
        .task { open() }
    }

    private func open() {
        guard controller == nil else { return }
        guard let host = model.hosts.host(hostID) else {
            error = "This computer was removed."
            return
        }
        do {
            controller = try model.sessions.open(host)
        } catch {
            self.error = error.localizedDescription
        }
    }
}
