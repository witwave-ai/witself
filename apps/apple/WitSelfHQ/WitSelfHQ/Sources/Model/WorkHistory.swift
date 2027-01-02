import Foundation

/// A report's days laid out in weeks, Monday first, for the two charts.
struct WorkHistory: Equatable, Sendable {
    /// The most weeks a chart shows: with more, a day on a phone would be too
    /// small to see and to tap.
    static let mostWeeks = 30

    struct Day: Equatable, Sendable {
        let day: CalendarDay
        let changes: Int
        let lines: Int
        /// 0 for a day without finished work, then 1 ... 4: the quarter of
        /// all working days its lines fall in.
        let level: Int
    }

    struct Week: Equatable, Sendable, Identifiable {
        let monday: CalendarDay
        /// Monday to Sunday. `nil` before the first day and after the last.
        let days: [Day?]
        let releases: Int

        var id: CalendarDay { monday }
        var lines: Int { days.reduce(0) { $0 + ($1?.lines ?? 0) } }
        var changes: Int { days.reduce(0) { $0 + ($1?.changes ?? 0) } }
    }

    /// The weeks on show, oldest first.
    let weeks: [Week]
    /// The first day on show.
    let first: CalendarDay
    /// Whether the weeks on show go back to the first change of all.
    let isWhole: Bool
    /// How many changes the last 30 days brought.
    let lately: Int

    init(_ report: ProgressReport) {
        let work = Dictionary(report.days.map { ($0.day, $0) }) { first, _ in first }
        let releases = Dictionary(report.releaseDays.map { ($0.day, $0.releases) }, uniquingKeysWith: +)
        let sizes = report.days.map(\.lines).sorted()
        let quarters = [1, 2, 3].map { sizes[sizes.count * $0 / 4] }

        // Every day from the last one back to the first change, or as far as
        // the charts reach.
        let last = report.through
        let origin = report.days[0].day
        let most = (Self.mostWeeks - 1) * 7 + Self.place(last) + 1
        var shown: [CalendarDay] = []
        for back in 0..<most {
            shown.append(last.adding(days: -back))
            if shown.last == origin { break }
        }
        shown.reverse()
        isWhole = shown[0] == origin
        first = shown[0]
        lately = (0..<30).reduce(0) { $0 + (work[last.adding(days: -$1)]?.changes ?? 0) }

        var weeks: [Week] = []
        var monday = shown[0].adding(days: -Self.place(shown[0]))
        let onShow = Set(shown)
        while weeks.isEmpty || onShow.contains(monday) {
            let days = (0..<7).map { monday.adding(days: $0) }
            weeks.append(Week(
                monday: monday,
                days: days.map { day in
                    guard onShow.contains(day) else { return nil }
                    let done = work[day]
                    let lines = done?.lines ?? 0
                    let level = done == nil ? 0 : 1 + quarters.filter { lines >= $0 }.count
                    return Day(day: day, changes: done?.changes ?? 0, lines: lines, level: level)
                },
                releases: days.reduce(0) { $0 + (releases[$1] ?? 0) }
            ))
            monday = monday.adding(days: 7)
        }
        self.weeks = weeks
    }

    /// How many days are on show, and how many of them brought finished work.
    var span: Int { weeks.reduce(0) { $0 + $1.days.count { $0 != nil } } }
    var active: Int { weeks.reduce(0) { $0 + $1.days.count { ($0?.changes ?? 0) > 0 } } }

    /// The months that begin on show: the week each begins in and its name.
    var months: [(week: Int, name: String)] {
        weeks.enumerated().compactMap { index, week in
            week.days.compactMap { $0?.day }.first { $0.day == 1 }
                .map { (index, CalendarDay.name(ofMonth: $0.month, short: true)) }
        }
    }

    /// Lines to the nearest thousand, or hundred for a small number: the last
    /// digits say nothing.
    static func rounded(_ lines: Int) -> Int {
        let step = lines >= 10_000 ? 1_000 : (lines >= 1_000 ? 100 : 1)
        return (lines + step / 2) / step * step
    }

    /// A day's place in its week: 0 is Monday, 6 is Sunday.
    private static func place(_ day: CalendarDay) -> Int {
        (day.weekday + 5) % 7
    }
}
