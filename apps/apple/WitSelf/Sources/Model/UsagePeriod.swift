/// The stretch of time the Usage screen covers.
enum UsagePeriod: Int, CaseIterable, Identifiable, Sendable {
    case day, week, month

    var id: Int { rawValue }

    /// How many bars a row holds: hours for the 24 hours, days otherwise.
    var barCount: Int {
        switch self {
        case .day: 24
        case .week: 7
        case .month: 31
        }
    }

    var title: String {
        switch self {
        case .day: "24 hours"
        case .week: "7 days"
        case .month: "31 days"
        }
    }

    /// "the last 7 days": for spoken summaries.
    var spoken: String {
        "the last \(title)"
    }
}
