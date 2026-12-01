import Foundation
import Observation

/// The user's preferences. Nothing secret: these live in UserDefaults.
@Observable
final class Settings {
    private let defaults: UserDefaults

    /// Ask for Face ID (or the passcode) when the app opens or comes back.
    var requireUnlock: Bool { didSet { defaults.set(requireUnlock, forKey: Keys.requireUnlock) } }
    /// Notify when a command exits, the terminal rings its bell, or a
    /// session needs attention while the app is in the background.
    var backgroundAlerts: Bool { didSet { defaults.set(backgroundAlerts, forKey: Keys.backgroundAlerts) } }
    /// Let the remote program put text on this phone's clipboard (OSC 52).
    /// Off by default: anything running on the host could otherwise plant
    /// text you might paste somewhere else.
    var allowHostClipboard: Bool { didSet { defaults.set(allowHostClipboard, forKey: Keys.allowHostClipboard) } }
    /// Keep the screen on while a terminal is open.
    var keepAwake: Bool { didSet { defaults.set(keepAwake, forKey: Keys.keepAwake) } }
    var fontSize: Double { didSet { defaults.set(fontSize, forKey: Keys.fontSize) } }

    static let fontSizes: ClosedRange<Double> = 9...24

    private enum Keys {
        static let requireUnlock = "requireUnlock"
        static let backgroundAlerts = "backgroundAlerts"
        static let allowHostClipboard = "allowHostClipboard"
        static let keepAwake = "keepAwake"
        static let fontSize = "fontSize"
    }

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        defaults.register(defaults: [
            Keys.requireUnlock: false,
            Keys.backgroundAlerts: false,
            Keys.allowHostClipboard: false,
            Keys.keepAwake: true,
            Keys.fontSize: 13.0,
        ])
        requireUnlock = defaults.bool(forKey: Keys.requireUnlock)
        backgroundAlerts = defaults.bool(forKey: Keys.backgroundAlerts)
        allowHostClipboard = defaults.bool(forKey: Keys.allowHostClipboard)
        keepAwake = defaults.bool(forKey: Keys.keepAwake)
        fontSize = min(max(defaults.double(forKey: Keys.fontSize), Self.fontSizes.lowerBound), Self.fontSizes.upperBound)
    }
}
