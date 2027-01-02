import Foundation

/// The repository's progress as `progress/make_progress.py` writes it.
///
/// The repository is public and so is every number in the file. It names no
/// person.
struct ProgressReport: Decodable, Equatable, Sendable {
    static let schema = "witself.progress.v1"

    /// A day with finished work.
    struct Day: Decodable, Equatable, Sendable {
        let day: CalendarDay
        /// How many changes were finished.
        let changes: Int
        /// How many lines they wrote or removed, generated files left out.
        let lines: Int
    }

    struct ReleaseDay: Decodable, Equatable, Sendable {
        let day: CalendarDay
        let releases: Int
    }

    /// A part of the product, and how many changes touched it lately.
    struct Part: Decodable, Equatable, Sendable {
        let name: String
        let changes: Int
    }

    /// A finished change or a release.
    struct Entry: Decodable, Equatable, Sendable {
        enum Kind: String, Decodable, Sendable {
            case change, release
        }

        let at: Date
        let kind: Kind
        let title: String
        /// The part a change belongs to; a release has none.
        let part: String?
    }

    let schema: String
    let generatedAt: Date
    /// The last day the numbers cover. It may still be going on.
    let through: CalendarDay
    let changes: Int
    let releases: Int
    /// The days with finished work, oldest first.
    let days: [Day]
    let releaseDays: [ReleaseDay]
    /// How many days `parts` covers.
    let partsDays: Int
    /// The parts, the one with most changes first.
    let parts: [Part]
    /// The latest changes and releases, newest first.
    let latest: [Entry]

    /// The name of the last 30 days: by their last day once that is past, so
    /// that an older report never passes for today's.
    func lately(today: CalendarDay) -> String {
        isCurrent(today: today) ? "last \(partsDays) days" : "\(partsDays) days to \(through.monthAndDay(short: true))"
    }

    /// Whether the report ends on the reader's day, give or take the one that
    /// time zones make.
    func isCurrent(today: CalendarDay) -> Bool {
        (-1...1).contains { through.adding(days: $0) == today }
    }

    enum Unreadable: Error {
        case schema(String), empty
    }

    init(json: Data) throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .iso8601
        let report = try decoder.decode(ProgressReport.self, from: json)
        guard report.schema == Self.schema else { throw Unreadable.schema(report.schema) }
        guard !report.days.isEmpty else { throw Unreadable.empty }
        self = report
    }

    /// The report this build was made with.
    static let bundled: ProgressReport = {
        guard let file = Bundle.main.url(forResource: "progress", withExtension: "json") else {
            fatalError("progress.json is not in the app")
        }
        do {
            return try ProgressReport(json: Data(contentsOf: file))
        } catch {
            fatalError("progress.json cannot be read: \(error)")
        }
    }()
}

/// A day reads and writes as in "2027-01-01".
extension CalendarDay: Decodable {
    init(from decoder: any Decoder) throws {
        let text = try decoder.singleValueContainer().decode(String.self)
        let parts = text.split(separator: "-", omittingEmptySubsequences: false).map { Int($0) }
        guard parts.count == 3, let year = parts[0], let month = parts[1], let day = parts[2],
              let read = CalendarDay(year: year, month: month, day: day) else {
            throw DecodingError.dataCorrupted(
                .init(codingPath: decoder.codingPath, debugDescription: "no day of the calendar: \(text)")
            )
        }
        self = read
    }
}
