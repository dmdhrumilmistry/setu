import BackgroundTasks
import Foundation
import Network
import UIKit
import UserNotifications

/// Keeps the app running for the background time iOS grants after you leave
/// it, and calls onEnding shortly before that time runs out.
@MainActor
final class BackgroundKeeper {
    private var task: UIBackgroundTaskIdentifier = .invalid
    private var timer: Timer?
    private var onEnding: (() -> Void)?

    var isActive: Bool { task != .invalid }

    func begin(onEnding: @escaping () -> Void) {
        guard task == .invalid else { return }
        self.onEnding = onEnding
        task = UIApplication.shared.beginBackgroundTask(withName: "setu.keep-connected") { [weak self] in
            // iOS calls this on the main thread when the time is up.
            MainActor.assumeIsolated { self?.finish(graceful: false) }
        }
        timer = Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated { self?.tick() }
        }
    }

    private func tick() {
        // Leave a few seconds for the sessions to close their connections
        // cleanly, so hosts learn at once that the phone has gone.
        if UIApplication.shared.backgroundTimeRemaining < 6 {
            finish(graceful: true)
        }
    }

    private func finish(graceful: Bool) {
        guard task != .invalid else { return }
        timer?.invalidate()
        timer = nil
        onEnding?()
        onEnding = nil
        let t = task
        task = .invalid
        if graceful {
            DispatchQueue.main.asyncAfter(deadline: .now() + 2) { UIApplication.shared.endBackgroundTask(t) }
        } else {
            UIApplication.shared.endBackgroundTask(t)
        }
    }

    /// The app is back: no background time needed.
    func end() {
        timer?.invalidate()
        timer = nil
        onEnding = nil
        if task != .invalid {
            UIApplication.shared.endBackgroundTask(task)
            task = .invalid
        }
    }
}

/// Background app refresh: iOS wakes the app now and then (how often is up
/// to iOS: it learns from how the app is used) to check in on kept sessions.
enum BackgroundRefresh {
    static var identifier: String { (Bundle.main.bundleIdentifier ?? "setu") + ".refresh" }

    /// Must run before the app finishes launching.
    static func register() {
        BGTaskScheduler.shared.register(forTaskWithIdentifier: identifier, using: .main) { task in
            MainActor.assumeIsolated {
                guard let task = task as? BGAppRefreshTask else { return task.setTaskCompleted(success: false) }
                handle(task)
            }
        }
    }

    static func schedule() {
        let request = BGAppRefreshTaskRequest(identifier: identifier)
        // Well within the hour the host holds a background session.
        request.earliestBeginDate = Date(timeIntervalSinceNow: 20 * 60)
        try? BGTaskScheduler.shared.submit(request)
    }

    @MainActor
    private static func handle(_ task: BGAppRefreshTask) {
        let sessions = AppModel.shared.sessions
        guard sessions.hasKeptSessions else {
            task.setTaskCompleted(success: true)
            return
        }
        schedule()
        let stop = sessions.refresh { ok in task.setTaskCompleted(success: ok) }
        task.expirationHandler = {
            DispatchQueue.main.async { MainActor.assumeIsolated { stop() } }
        }
    }
}

/// Tells the app when the network path changes (Wi-Fi to cellular, a new
/// network, back online), so sessions check their connection at once
/// instead of waiting for it to time out.
@MainActor
final class NetworkMonitor {
    var onChange: (() -> Void)?
    private let monitor = NWPathMonitor()
    private var last: (NWPath.Status, [NWInterface.InterfaceType])?

    func start() {
        monitor.pathUpdateHandler = { [weak self] path in
            let status = path.status
            let kinds = path.availableInterfaces.map(\.type)
            DispatchQueue.main.async { MainActor.assumeIsolated { self?.update(status, kinds) } }
        }
        monitor.start(queue: DispatchQueue(label: "setu.network"))
    }

    private func update(_ status: NWPath.Status, _ kinds: [NWInterface.InterfaceType]) {
        defer { last = (status, kinds) }
        guard let last, status == .satisfied else { return }
        if last.0 != status || last.1 != kinds { onChange?() }
    }
}

/// Local notifications for what happens while you are away. They name the
/// computer, never terminal content, since they show on the lock screen.
@MainActor
final class Notifier {
    private let settings: Settings

    init(settings: Settings) { self.settings = settings }

    func requestPermission() async -> Bool {
        (try? await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge])) ?? false
    }

    func post(host: UUID, title: String, body: String) {
        guard settings.backgroundAlerts else { return }
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.sound = .default
        content.threadIdentifier = host.uuidString
        content.userInfo = ["host": host.uuidString]
        let request = UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil)
        UNUserNotificationCenter.current().add(request)
    }
}
