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
        case schema(String), senseless
    }

    init(json: Data) throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .iso8601
        // The form first: of another form, the rest need not fit.
        let form = try decoder.decode(Form.self, from: json)
        guard form.schema == Self.schema else { throw Unreadable.schema(form.schema) }
        let report = try decoder.decode(ProgressReport.self, from: json)
        guard report.makesSense else { throw Unreadable.senseless }
        self = report
    }

    private struct Form: Decodable {
        let schema: String
    }

    /// Whether the charts can show it. The file comes from outside the app,
    /// so nothing in it is taken on trust: no number is out of proportion, the
    /// days are in order, and no name is missing or endless.
    private var makesSense: Bool {
        let counts = 0...100_000_000
        func inOrder(_ days: [CalendarDay]) -> Bool {
            zip(days, days.dropFirst()).allSatisfy { $0.isBefore($1) }
        }
        func isName(_ text: String, atMost length: Int) -> Bool {
            !text.isEmpty && text.count <= length
        }
        guard let last = days.last?.day, days.count <= 20_000, releaseDays.count <= 20_000 else { return false }
        return counts.contains(changes) && counts.contains(releases)
            && days.allSatisfy { counts.contains($0.changes) && counts.contains($0.lines) }
            && releaseDays.allSatisfy { counts.contains($0.releases) }
            && inOrder(days.map(\.day)) && inOrder(releaseDays.map(\.day))
            && !through.isBefore(last)
            // The day it ends on is the day it was made, in some time zone.
            && (-2...2).contains { through.adding(days: $0) == CalendarDay(generatedAt) }
            && (1...366).contains(partsDays)
            && parts.count <= 20 && Set(parts.map(\.name)).count == parts.count
            && parts.allSatisfy { isName($0.name, atMost: 60) && counts.contains($0.changes) }
            && latest.count <= 100
            && latest.allSatisfy { isName($0.title, atMost: 200) && isName($0.part ?? "-", atMost: 60) }
    }

    /// The file this build was made with.
    static let bundledFile: Data = {
        guard let place = Bundle.main.url(forResource: "progress", withExtension: "json"),
              let file = try? Data(contentsOf: place) else {
            fatalError("progress.json is not in the app")
        }
        return file
    }()

    /// The report this build was made with.
    static let bundled: ProgressReport = {
        do {
            return try ProgressReport(json: bundledFile)
        } catch {
            fatalError("progress.json cannot be read: \(error)")
        }
    }()
}

private extension CalendarDay {
    func isBefore(_ other: CalendarDay) -> Bool {
        (year, month, day) < (other.year, other.month, other.day)
    }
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
