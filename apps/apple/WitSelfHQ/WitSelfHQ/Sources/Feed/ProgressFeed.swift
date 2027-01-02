import Foundation
import Network
import Observation

/// The numbers on screen, and how they stay current.
///
/// The screen is never empty and never waits: it opens with the newest
/// numbers the device has and takes newer ones over when they arrive. When
/// they do not, the numbers stay and the screen says why.
@MainActor
@Observable
final class ProgressFeed {
    private(set) var report: ProgressReport
    /// Whether the screen says that it is asking. A check nobody waits for is
    /// not shown.
    private(set) var isChecking = false
    /// What kept the last check from bringing the newest numbers. It stays
    /// until a check succeeds, so that the screen does not flicker.
    private(set) var trouble: FeedTrouble?
    /// When GitHub last answered with its numbers, in this launch.
    private(set) var checkedAt: Date?

    @ObservationIgnored private let source: ProgressSource
    @ObservationIgnored private var tag: String?
    @ObservationIgnored private var running: Task<Void, Never>?
    /// When the last check ended.
    @ObservationIgnored private var settledAt: ContinuousClock.Instant?
    /// When the screen began to say that it is asking.
    @ObservationIgnored private var shownSince: ContinuousClock.Instant?
    @ObservationIgnored private var turn = 0

    init(source: ProgressSource) {
        self.source = source
        report = .bundled
        // The newer of the saved and the built-in numbers: an update of the
        // app can bring newer ones than the last check did.
        if case .live = source, let saved = SavedFile.read(),
           let report = try? ProgressReport(json: saved.file), !Self.isAhead(report),
           report.generatedAt >= self.report.generatedAt {
            self.report = report
            tag = saved.tag
        }
    }

    /// Whether there is anywhere to ask.
    var isLive: Bool { source != .none }

    // MARK: Staying current

    /// Checks now and then every five minutes, until cancelled: GitHub renews
    /// its copy of a file that often. After a trouble it checks every minute.
    func stayCurrent() async {
        guard isLive else { return }
        await refresh()
        while !Task.isCancelled {
            guard (try? await Task.sleep(for: .seconds(60))) != nil else { return }
            // Someone else may have checked in the meantime, with or without
            // trouble. A little early counts as due.
            let isDue = settledAt.map { $0.duration(to: .now) > .seconds(290) } ?? true
            if trouble != nil || isDue {
                await refresh(quietly: true)
            }
        }
    }

    /// Checks as soon as the connection is back, until cancelled.
    func followConnection() async {
        guard case .live = source else { return }
        var isFirst = true
        for await path in NWPathMonitor() {
            // The first word is how things stand, and no change.
            defer { isFirst = false }
            guard path.status == .satisfied, !isFirst else { continue }
            // A check that is under way may have failed just before: it is
            // not told that the connection is back, so it cannot stand in.
            await running?.value
            if trouble != nil {
                await refresh(quietly: true)
            }
        }
    }

    /// Checks for newer numbers, and returns when that is settled. Whoever
    /// asks during a check waits for that one.
    func refresh(quietly: Bool = false) async {
        guard isLive else { return }
        if !quietly, !isChecking {
            isChecking = true
            shownSince = .now
        }
        if running == nil {
            running = Task {
                await check()
                // The answer is on screen by now: only the word that the app
                // is asking stays long enough to be read.
                while !Task.isCancelled, let shownSince, shownSince.duration(to: .now) < Self.leastShown {
                    try? await Task.sleep(until: shownSince + Self.leastShown, clock: .continuous)
                }
                guard !Task.isCancelled else { return }
                running = nil
                isChecking = false
                shownSince = nil
            }
        }
        await running?.value
    }

    /// The app is leaving the screen: a check the system cuts off there is no
    /// trouble to report.
    func pause() {
        running?.cancel()
        running = nil
        isChecking = false
        shownSince = nil
    }

    // MARK: One check

    /// How long the screen says at least that it is asking: less is a flicker.
    private static let leastShown = Duration.milliseconds(700)
    /// The waits before asking again after a trouble that may pass.
    private static let waits: [Duration] = [.seconds(1), .seconds(3)]
    /// From here on it does not ask again: somebody is looking at it.
    private static let patience = Duration.seconds(12)

    /// Whether a report says that it was made later than now, by more than a
    /// clock set wrong by a time zone. It must not keep true numbers away.
    private static func isAhead(_ report: ProgressReport) -> Bool {
        report.generatedAt.timeIntervalSinceNow > 86_400
    }

    private func check() async {
        let began = ContinuousClock.now
        let turn = turn
        self.turn += 1
        var waits = Self.waits[...]
        var found: FeedTrouble?
        var answer: ProgressSource.Answer?
        while answer == nil {
            do {
                answer = try await source.ask(tag: tag, turn: turn)
            } catch {
                guard !Task.isCancelled else { return }
                let trouble = FeedTrouble(error)
                guard trouble.mayPass, began.duration(to: .now) < Self.patience, let wait = waits.popFirst() else {
                    found = trouble
                    break
                }
                try? await Task.sleep(for: wait)
                guard !Task.isCancelled else { return }
            }
        }
        guard !Task.isCancelled else { return }

        if let answer {
            // GitHub's copies are renewed one by one, so an answer can be
            // older than the last: the screen never goes back.
            if case .new(let report, let file, let tag) = answer,
               report.generatedAt >= self.report.generatedAt || Self.isAhead(self.report) {
                self.report = report
                self.tag = tag
                if case .live = source {
                    Task { await SavedFile(file: file, tag: tag).write() }
                }
            }
            checkedAt = .now
            let made = report.generatedAt
            found = made.timeIntervalSinceNow < -source.oldAge ? .old(made) : nil
        }
        trouble = found
        settledAt = .now
    }
}
