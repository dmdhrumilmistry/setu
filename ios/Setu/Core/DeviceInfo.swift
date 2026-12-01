import Foundation
import Setukit
import UIKit

/// What the app tells hosts about itself, for their audit logs. Hosts never
/// base access decisions on it (only the device key's signature counts),
/// and none of it identifies a person: no device name, no account.
enum DeviceInfo {
    static var appVersion: String {
        Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0"
    }

    /// A random id per installation, so a host's audit log can tell repeat
    /// visits from new devices. It is not derived from any hardware id.
    static func installationID(keychain: Keychain = Keychain(service: "setu.device")) -> String {
        if let data = try? keychain.get("installation-id"), let id = String(data: data, encoding: .utf8), id.count == 32 {
            return id
        }
        let id = UUID().uuidString.replacingOccurrences(of: "-", with: "").lowercased()
        try? keychain.set(Data(id.utf8), for: "installation-id")
        return id
    }

    @MainActor
    static func config(resumeToken: Data?) -> SetukitConfig {
        let c = SetukitConfig()
        c.app = "setu-ios"
        c.appVersion = appVersion
        c.deviceID = installationID()
        c.os = UIDevice.current.systemName
        c.osVersion = UIDevice.current.systemVersion
        c.model = UIDevice.current.model // "iPhone" or "iPad", not the device's name
        c.language = Locale.current.language.languageCode?.identifier ?? ""
        c.timezone = TimeZone.current.identifier
        c.resumeToken = resumeToken
        #if DEBUG
        c.verbose = true
        #endif
        return c
    }
}
