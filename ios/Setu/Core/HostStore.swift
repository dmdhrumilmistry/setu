import Foundation
import Observation
import Setukit

/// A share saved in the app.
struct Host: Codable, Identifiable, Hashable {
    var id: UUID
    /// The name the user gave it.
    var name: String
    /// The invite link, without any pairing code. It holds the share's
    /// secret, which is why hosts live in the Keychain.
    var link: String
    /// Identifies the share without its secret (Setukit Invite.shareID).
    var shareID: String
    var addedAt: Date
    /// What the host reported on the last connection.
    var hostName: String?
    var command: String?
    var viewOnly: Bool?
    var lastConnectedAt: Date?
}

/// The saved hosts, one Keychain item each.
@Observable
final class HostStore {
    private(set) var hosts: [Host] = []
    private(set) var loadError: String?
    private let keychain: Keychain

    init(keychain: Keychain = Keychain(service: "setu.hosts")) {
        self.keychain = keychain
        load()
    }

    func load() {
        do {
            let decoder = JSONDecoder()
            hosts = try keychain.accounts().compactMap { (account: String) -> Host? in
                guard let data = try keychain.get(account) else { return nil }
                return try? decoder.decode(Host.self, from: data)
            }
            .sorted { ($0.lastConnectedAt ?? $0.addedAt) > ($1.lastConnectedAt ?? $1.addedAt) }
            loadError = nil
        } catch {
            loadError = error.localizedDescription
        }
    }

    func host(_ id: UUID) -> Host? { hosts.first { $0.id == id } }

    /// Checks and saves an invite. Saving a share that is already saved
    /// updates it instead of adding a duplicate. pairingLink is the full
    /// link when it carries a one-time pairing code: use it for the next
    /// connection only.
    func add(link raw: String, name: String) throws -> (host: Host, pairingLink: String?) {
        var error: NSError?
        let parsed = SetukitParseInvite(raw, &error)
        guard let invite = parsed, error == nil else {
            throw error ?? CocoaError(.formatting)
        }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        var host: Host
        if var existing = hosts.first(where: { $0.shareID == invite.shareID }) {
            existing.link = invite.link
            if !trimmed.isEmpty { existing.name = trimmed }
            host = existing
        } else {
            host = Host(id: UUID(), name: trimmed.isEmpty ? "Computer \(hosts.count + 1)" : trimmed,
                        link: invite.link, shareID: invite.shareID, addedAt: Date())
        }
        try save(host)
        return (host, invite.hasPairing ? raw.trimmingCharacters(in: .whitespacesAndNewlines) : nil)
    }

    func save(_ host: Host) throws {
        try keychain.set(try JSONEncoder().encode(host), for: host.id.uuidString)
        if let i = hosts.firstIndex(where: { $0.id == host.id }) {
            hosts[i] = host
        } else {
            hosts.insert(host, at: 0)
        }
    }

    func rename(_ id: UUID, to name: String) {
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard var h = host(id), !name.isEmpty else { return }
        h.name = name
        try? save(h)
    }

    func remove(_ id: UUID) {
        try? keychain.delete(id.uuidString)
        hosts.removeAll { $0.id == id }
    }

    func removeAll() {
        try? keychain.deleteAll()
        hosts = []
    }
}
