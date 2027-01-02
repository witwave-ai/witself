import Foundation

/// Why the newest numbers are not on screen.
enum FeedTrouble: Error, Equatable, Sendable {
    case offline
    /// No answer in time.
    case slow
    /// No connection to GitHub, or an answer that is no file.
    case unavailable
    /// A file that cannot be read or makes no sense.
    case damaged
    /// A file of a form this build does not know.
    case needsUpdate
    /// GitHub answers, and has had nothing newer since this moment.
    case old(Date)

    /// Whether asking again a moment later can help. Without a connection it
    /// cannot: the feed asks again when the connection is back.
    var mayPass: Bool {
        self == .slow || self == .unavailable || self == .damaged
    }

    init(_ error: any Error) {
        switch error {
        case let trouble as FeedTrouble:
            self = trouble
        case let error as URLError:
            switch error.code {
            case .notConnectedToInternet, .dataNotAllowed, .internationalRoamingOff, .callIsActive:
                self = .offline
            case .timedOut:
                self = .slow
            default:
                // Also where GitHub's name is not found: that happens for a
                // moment on a network just joined, with a connection.
                self = .unavailable
            }
        case ProgressReport.Unreadable.schema:
            self = .needsUpdate
        default:
            self = .damaged
        }
    }

    // MARK: In words

    func title(now: Date) -> String {
        switch self {
        case .offline: "No internet connection"
        case .slow: "GitHub is taking too long"
        case .unavailable: "GitHub is not answering"
        case .damaged: "The new numbers arrived damaged"
        case .needsUpdate: "The new numbers need a newer app"
        case .old(let since): "No new numbers since \(Moment.short(since, now: now))"
        }
    }

    var symbol: String {
        switch self {
        case .offline: "wifi.slash"
        case .slow: "hourglass"
        case .unavailable: "icloud.slash"
        case .damaged: "exclamationmark.triangle"
        case .needsUpdate: "arrow.down.app"
        case .old: "clock.badge.exclamationmark"
        }
    }
}
