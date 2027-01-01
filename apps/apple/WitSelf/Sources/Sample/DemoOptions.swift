import Foundation

/// Launch arguments for tests and screenshots.
///
/// - `-WSDemoHour 16.2` pins the local clock to that hour of the day. A
///   number beyond the clock's 24 is the hour of the day it comes to: 40.2
///   and -7.8 are 16.2 as well.
/// - `-WSDemoDate 2026-12-30` pins the local day.
/// - `-WSDemoStill 1` holds the screen still: no sample events, no counting
///   seconds, no pulse.
/// - `-WSDemoTab usage` opens on that tab: `now`, `usage` or `account`.
/// - `-WSDemoPeriod 31` opens the Usage screen on that period: `24`, `7` or
///   `31`.
///
/// They are read from the process's own arguments. The user-defaults API,
/// which would also deliver them, may only be used with a reason declared in
/// a privacy manifest, and this app ships none.
struct DemoOptions: Equatable, Sendable {
    var pinnedHour: Double?
    var pinnedDay: CalendarDay?
    var isStill: Bool
    var tab: AppTab?
    var period: UsagePeriod?

    init(
        pinnedHour: Double? = nil,
        pinnedDay: CalendarDay? = nil,
        isStill: Bool = false,
        tab: AppTab? = nil,
        period: UsagePeriod? = nil
    ) {
        self.pinnedHour = pinnedHour
        self.pinnedDay = pinnedDay
        self.isStill = isStill
        self.tab = tab
        self.period = period
    }

    /// Reads the options from a process's arguments: each name is followed
    /// by its value, and where a name is given twice the later one counts.
    /// A value that cannot be read leaves the option as it was.
    init(arguments: [String]) {
        self.init()
        for (name, value) in zip(arguments, arguments.dropFirst()) {
            switch name {
            case "-WSDemoHour":
                if let hours = Double(value), let hour = Self.hourOfDay(hours) {
                    pinnedHour = hour
                }
            case "-WSDemoDate":
                let parts = value.split(separator: "-", omittingEmptySubsequences: false).map { Int($0) }
                if parts.count == 3, let year = parts[0], let month = parts[1], let day = parts[2],
                   let pinned = CalendarDay(year: year, month: month, day: day) {
                    pinnedDay = pinned
                }
            case "-WSDemoStill":
                isStill = NSString(string: value).boolValue
            case "-WSDemoTab":
                if let named = AppTab.allCases.first(where: { $0.key == value.lowercased() }) {
                    tab = named
                }
            case "-WSDemoPeriod":
                if let named = UsagePeriod.allCases.first(where: { String($0.barCount) == value }) {
                    period = named
                }
            default:
                break
            }
        }
    }

    /// The hour of the day, from 0 up to but not including 24, that a
    /// number of hours comes to. `nil` unless the number is finite.
    static func hourOfDay(_ hours: Double) -> Double? {
        guard hours.isFinite else { return nil }
        // The remainder is exact, and between -24 and 24.
        var hour = hours.truncatingRemainder(dividingBy: 24)
        if hour < 0 {
            hour += 24
        }
        // A moment before midnight too short to tell from it rounds up to
        // 24 itself: it stays the last moment of the day.
        return min(hour, (24.0).nextDown)
    }

    /// The options this launch was started with.
    static var launch: DemoOptions {
        DemoOptions(arguments: ProcessInfo.processInfo.arguments)
    }
}
