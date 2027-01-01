import Foundation

/// A moment in the words of the person who reads it: their clock, their day.
enum Moment {
    /// As in "today, 3:08 PM", "yesterday, 9:10 PM" and "Dec 28, 4:00 PM".
    static func words(_ moment: Date, now: Date) -> String {
        "\(day(moment, now: now)), \(time(moment))"
    }

    /// As in "3:08 PM" on the same day, then "yesterday" and "Dec 28".
    static func short(_ moment: Date, now: Date) -> String {
        CalendarDay(moment) == CalendarDay(now) ? time(moment) : day(moment, now: now)
    }

    private static func day(_ moment: Date, now: Date) -> String {
        let day = CalendarDay(moment)
        let today = CalendarDay(now)
        if day == today { return "today" }
        if day == today.adding(days: -1) { return "yesterday" }
        return day.monthAndDay(short: true)
    }

    private static func time(_ moment: Date) -> String {
        moment.formatted(date: .omitted, time: .shortened)
    }
}
