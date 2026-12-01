import LocalAuthentication
import Observation
import SwiftUI
import UIKit
import UserNotifications

@main
struct SetuApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    @Environment(\.scenePhase) private var scenePhase
    private var model: AppModel { AppModel.shared }

    var body: some Scene {
        WindowGroup {
            RootView()
                .environment(model)
                .preferredColorScheme(.dark)
        }
        .onChange(of: scenePhase) { _, phase in
            model.scenePhaseChanged(phase)
        }
    }
}

/// The app's state: saved hosts, open sessions, settings, the lock.
@MainActor
@Observable
final class AppModel {
    static let shared = AppModel()

    let settings: Settings
    let hosts: HostStore
    let sessions: SessionManager
    /// Covered by the lock screen until Face ID (or the passcode) succeeds.
    private(set) var locked: Bool
    /// A host to show, from a tapped notification.
    var openHostID: UUID?
    private var unlocking = false

    private init() {
        settings = Settings()
        hosts = HostStore()
        sessions = SessionManager(hosts: hosts, settings: settings)
        locked = settings.requireUnlock
    }

    func scenePhaseChanged(_ phase: ScenePhase) {
        switch phase {
        case .background:
            sessions.enterBackground()
            if settings.requireUnlock { locked = true }
        case .active:
            sessions.enterForeground()
            if locked { Task { await unlock() } }
        default:
            break
        }
    }

    /// Whether this phone can lock the app: it needs a passcode.
    var canLock: Bool {
        LAContext().canEvaluatePolicy(.deviceOwnerAuthentication, error: nil)
    }

    func unlock() async {
        guard locked, !unlocking else { return }
        guard canLock else {
            locked = false // no passcode set: nothing to check against
            return
        }
        unlocking = true
        defer { unlocking = false }
        let context = LAContext()
        let ok = (try? await context.evaluatePolicy(.deviceOwnerAuthentication, localizedReason: "Unlock your terminals")) ?? false
        if ok { locked = false }
    }

    /// Turns the lock on only after proving the user can unlock it.
    func setRequireUnlock(_ on: Bool) async {
        guard on else {
            settings.requireUnlock = false
            return
        }
        let ok = (try? await LAContext().evaluatePolicy(.deviceOwnerAuthentication, localizedReason: "Require Face ID for setu")) ?? false
        settings.requireUnlock = ok
    }
}

final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    func application(_ application: UIApplication,
                     didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil) -> Bool {
        BackgroundRefresh.register()
        UNUserNotificationCenter.current().delegate = self
        // Pick up sessions iOS terminated the app in the middle of.
        AppModel.shared.sessions.restore()
        return true
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
                                            didReceive response: UNNotificationResponse,
                                            withCompletionHandler completionHandler: @escaping () -> Void) {
        let id = (response.notification.request.content.userInfo["host"] as? String).flatMap(UUID.init(uuidString:))
        DispatchQueue.main.async {
            MainActor.assumeIsolated { AppModel.shared.openHostID = id }
            completionHandler()
        }
    }
}

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        HostListView()
            // The app switcher snapshot must not show a terminal.
            .overlay { if scenePhase != .active { PrivacyShield() } }
            .overlay { if model.locked { LockView() } }
    }
}
