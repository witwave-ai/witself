import Foundation

/// A day of the Gregorian calendar, without a time of day or a time zone.
struct CalendarDay: Hashable, Sendable {
    /// The Gregorian calendar in UTC. Every day there is 24 hours long, so
    /// counting days never meets a clock change.
    private static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    private static let secondsPerDay: TimeInterval = 86_400

    /// Noon of the day, in UTC.
    private let noon: Date

    /// `nil` unless the three numbers name a day of the calendar.
    init?(year: Int, month: Int, day: Int) {
        // Only numbers a date can have are put to the calendar.
        guard (1...9999).contains(year), (1...12).contains(month), (1...31).contains(day) else { return nil }
        let parts = DateComponents(year: year, month: month, day: day, hour: 12)
        guard parts.isValidDate(in: Self.calendar),
              let noon = Self.calendar.date(from: parts) else { return nil }
        self.noon = noon
    }

    /// The day `date` falls on in `timeZone`.
    init(_ date: Date, in timeZone: TimeZone = .current) {
        var local = Self.calendar
        local.timeZone = timeZone
        var parts = local.dateComponents([.year, .month, .day], from: date)
        parts.hour = 12
        noon = Self.calendar.date(from: parts) ?? date
    }

    private init(noon: Date) {
        self.noon = noon
    }

    var year: Int { Self.calendar.component(.year, from: noon) }
    var month: Int { Self.calendar.component(.month, from: noon) }
    var day: Int { Self.calendar.component(.day, from: noon) }

    /// The day of the week: 1 is Sunday, 7 is Saturday.
    var weekday: Int { Self.calendar.component(.weekday, from: noon) }

    var isWeekend: Bool {
        weekday == 1 || weekday == 7
    }

    /// The day `days` later, or earlier for a negative number.
    func adding(days: Int) -> CalendarDay {
        CalendarDay(noon: noon.addingTimeInterval(Double(days) * Self.secondsPerDay))
    }

    // MARK: In words

    private static let months = [
        "January", "February", "March", "April", "May", "June",
        "July", "August", "September", "October", "November", "December",
    ]

    /// The name of month 1 ... 12, cut to three letters with `short`.
    static func name(ofMonth month: Int, short: Bool) -> String {
        let name = months[month - 1]
        return short ? String(name.prefix(3)) : name
    }

    /// As in "July 28", or "Jul 28" with `short`.
    func monthAndDay(short: Bool) -> String {
        "\(Self.name(ofMonth: month, short: short)) \(day)"
    }

    /// As in "Jul 28, 2026".
    var monthDayAndYear: String {
        "\(monthAndDay(short: true)), \(year)"
    }
}
