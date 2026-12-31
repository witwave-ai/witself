import Foundation

/// Launch arguments for tests and screenshots.
///
/// - `-WSDemoHour 16.2` pins the local clock to that hour of the day.
/// - `-WSDemoStill 1` holds the screen still: no sample events, no counting
///   seconds, no pulse.
struct DemoOptions: Equatable, Sendable {
    var pinnedHour: Double?
    var isStill: Bool

    init(pinnedHour: Double? = nil, isStill: Bool = false) {
        self.pinnedHour = pinnedHour
        self.isStill = isStill
    }

    init(defaults: UserDefaults) {
        var pinned: Double?
        if let raw = defaults.object(forKey: "WSDemoHour") {
            let value = (raw as? NSNumber)?.doubleValue ?? Double("\(raw)")
            if let value, value.isFinite {
                pinned = value - 24 * (value / 24).rounded(.down)
            }
        }
        self.init(pinnedHour: pinned, isStill: defaults.bool(forKey: "WSDemoStill"))
    }

    /// The options this launch was started with.
    static var launch: DemoOptions {
        DemoOptions(defaults: .standard)
    }
}
