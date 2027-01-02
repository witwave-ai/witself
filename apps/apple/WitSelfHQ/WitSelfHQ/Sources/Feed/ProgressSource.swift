import Foundation

/// Where newer numbers come from.
enum ProgressSource: Equatable, Sendable {
    /// Nowhere: the app keeps the numbers it was built with.
    case none
    /// The public file that the repository keeps about itself. It asks for no
    /// account and no key.
    case live(URL)
    /// Made up for a test or a picture, without a network.
    case rehearsal(Rehearsal)

    enum Rehearsal: Equatable, Sendable {
        /// Newer numbers, after a wait.
        case arrives
        /// No connection at first, newer numbers when asked again.
        case recovers
        case fails(URLError.Code)
        /// A file with a number no count can have.
        case damaged
        /// A file of a later form.
        case needsUpdate
        /// The same numbers as ever, at once called old.
        case old
    }

    static let gitHub = ProgressSource.live(
        URL(string: "https://raw.githubusercontent.com/witwave-ai/witself/hq-progress/progress.json")!
    )

    enum Answer: Sendable {
        /// Still the file with the tag that was sent along.
        case unchanged
        case new(ProgressReport, file: Data, tag: String?)
    }

    /// Asks once.
    /// - Parameters:
    ///   - tag: the mark GitHub gave the file the app has, so that the same
    ///     file is not sent again.
    ///   - turn: how often the feed has asked before; only a rehearsal cares.
    func ask(tag: String?, turn: Int) async throws -> Answer {
        switch self {
        case .none:
            return .unchanged
        case .live(let address):
            return try await Self.fetch(address, tag: tag)
        case .rehearsal(let rehearsal):
            // A test first looks seconds after the launch: the longer wait
            // leaves it the time to see that the app is asking.
            try await Task.sleep(for: .seconds(rehearsal == .arrives ? 10 : 1.5))
            switch rehearsal {
            case .fails(let code): throw URLError(code)
            case .recovers where turn == 0: throw URLError(.notConnectedToInternet)
            case .recovers, .arrives: return try Self.rehearsed()
            case .damaged: return try Self.rehearsed { $0["changes"] = -1 }
            case .needsUpdate: return try Self.rehearsed { $0["schema"] = "witself.progress.v2" }
            case .old: return .unchanged
            }
        }
    }

    /// Numbers older than this, in seconds, are no longer called current: the
    /// repository renews them many times a day.
    var oldAge: TimeInterval {
        self == .rehearsal(.old) ? 0 : 26 * 3_600
    }

    // MARK: GitHub

    /// The file is about 25 KB.
    private static let mostBytes = 2_000_000

    private static let session: URLSession = {
        let settings = URLSessionConfiguration.ephemeral
        settings.timeoutIntervalForRequest = 10
        settings.timeoutIntervalForResource = 20
        settings.waitsForConnectivity = false
        settings.httpShouldSetCookies = false
        settings.urlCache = nil
        settings.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: settings)
    }()

    private static func fetch(_ address: URL, tag: String?) async throws -> Answer {
        var request = URLRequest(url: address)
        if let tag {
            request.setValue(tag, forHTTPHeaderField: "If-None-Match")
        }
        let (file, response) = try await session.data(for: request)
        guard let response = response as? HTTPURLResponse, response.url?.host() == address.host() else {
            throw FeedTrouble.unavailable
        }
        switch response.statusCode {
        case 200:
            guard file.count <= mostBytes else { throw FeedTrouble.damaged }
            return .new(try ProgressReport(json: file), file: file, tag: response.value(forHTTPHeaderField: "ETag"))
        case 304 where tag != nil:
            return .unchanged
        default:
            throw FeedTrouble.unavailable
        }
    }

    // MARK: Rehearsal

    /// The built-in numbers and one change more, read as a file from GitHub is.
    private static func rehearsed(_ spoil: (inout [String: Any]) -> Void = { _ in }) throws -> Answer {
        guard var document = try JSONSerialization.jsonObject(with: ProgressReport.bundledFile) as? [String: Any],
              let changes = document["changes"] as? Int,
              let latest = document["latest"] as? [[String: Any]] else { throw FeedTrouble.damaged }
        let now = Date.now.formatted(.iso8601)
        document["changes"] = changes + 1
        document["generated_at"] = now
        document["latest"] = [["at": now, "kind": "change", "title": "A change made up for a rehearsal"]] + latest
        spoil(&document)
        let file = try JSONSerialization.data(withJSONObject: document)
        return .new(try ProgressReport(json: file), file: file, tag: nil)
    }
}
