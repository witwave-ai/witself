import Foundation

/// Launch arguments for tests and screenshots.
///
/// - `-WSDemoHour 16.2` pins the local clock to that hour of the day.
/// - `-WSDemoStill 1` holds the screen still: no sample events, no counting
///   seconds, no pulse.
///
/// They are read from the process's own arguments. The user-defaults API,
/// which would also deliver them, may only be used with a reason declared in
/// a privacy manifest, and this app ships none.
struct DemoOptions: Equatable, Sendable {
    var pinnedHour: Double?
    var isStill: Bool

    init(pinnedHour: Double? = nil, isStill: Bool = false) {
        self.pinnedHour = pinnedHour
        self.isStill = isStill
    }

    /// Reads the options from a process's arguments: each name is followed
    /// by its value, and where a name is given twice the later one counts.
    init(arguments: [String]) {
        var pinned: Double?
        var still = false
        for (name, value) in zip(arguments, arguments.dropFirst()) {
            switch name {
            case "-WSDemoHour":
                if let hour = Double(value), hour.isFinite {
                    pinned = hour - 24 * (hour / 24).rounded(.down)
                }
            case "-WSDemoStill":
                still = NSString(string: value).boolValue
            default:
                break
            }
        }
        self.init(pinnedHour: pinned, isStill: still)
    }

    /// The options this launch was started with.
    static var launch: DemoOptions {
        DemoOptions(arguments: ProcessInfo.processInfo.arguments)
    }
}
