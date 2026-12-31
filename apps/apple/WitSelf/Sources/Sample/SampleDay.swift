/// One agent's last 24 hours, by kind and by hour of the day (0 ... 23).
///
/// The hour the clock is in is the newest of the 24, the hour after it on
/// the dial the oldest. The day is drawn from the agent's seed and day
/// shape, so it is the same at every launch and plausible at any hour. An
/// hour the clock reaches while the app is open starts empty and holds only
/// the sample events recorded in it.
struct SampleDay: Equatable, Sendable {
    static let hours = 24

    /// Entries in one hour at full brightness, by `ActivityKind`.
    private static let peaks: [Double] = [69.9, 18.14, 10, 3.7, 4, 2, 3]

    /// How bright each cell is, 0 ... 1; 0 means no entry in that hour.
    private(set) var intensity: [[Double]]
    /// How many entries each cell stands for.
    private(set) var counts: [[Int]]
    /// Sample events recorded since launch, kept apart so that a new hour
    /// can carry them over.
    private var recorded: [[Int]]
    private let volume: Double

    /// - Parameters:
    ///   - currentHour: the local hour of the day, 0 ... 23.
    ///   - hoursSinceLaunch: how many hours the clock has moved on since the
    ///     app opened; those hours hold recorded events only.
    ///   - previous: the day shown until now; its recorded events carry over.
    init(agent: SampleAgent, currentHour: Int, hoursSinceLaunch: Int = 0, carrying previous: SampleDay? = nil) {
        let launchHour = ((currentHour - hoursSinceLaunch) % Self.hours + Self.hours) % Self.hours
        let kinds = ActivityKind.allCases
        var intensity = Self.drawnIntensity(for: agent)

        // An idle agent had written nothing for a while when the app opened.
        for back in 0..<min(agent.quietHours, Self.hours) {
            let hour = (launchHour - back + Self.hours) % Self.hours
            for kind in kinds {
                intensity[kind.rawValue][hour] = 0
            }
        }

        // An agent that is working had entries in the hour the app opened in.
        if agent.isLive {
            let operations = ActivityKind.operations.rawValue
            let transcripts = ActivityKind.transcripts.rawValue
            intensity[operations][launchHour] = max(intensity[operations][launchHour], 0.3)
            intensity[transcripts][launchHour] = max(intensity[transcripts][launchHour], 0.25)
        }

        // The hours reached since then are new: what the dial showed there
        // was a day old, and they start empty.
        for back in 0..<min(max(hoursSinceLaunch, 0), Self.hours) {
            let hour = (currentHour - back + Self.hours) % Self.hours
            for kind in kinds {
                intensity[kind.rawValue][hour] = 0
            }
        }

        self.intensity = intensity
        self.volume = agent.volume
        self.counts = Self.counts(of: intensity, volume: agent.volume)
        self.recorded = [[Int]](repeating: [Int](repeating: 0, count: Self.hours), count: kinds.count)

        if let previous {
            for kind in kinds {
                for hour in 0..<Self.hours where hour != currentHour {
                    for _ in 0..<previous.recorded[kind.rawValue][hour] {
                        record(kind, at: hour)
                    }
                }
            }
        }
    }

    /// The agent's day as its seed and day shape draw it, before the hour
    /// the app opened in is taken into account: how bright each cell is.
    private static func drawnIntensity(for agent: SampleAgent) -> [[Double]] {
        let kinds = ActivityKind.allCases
        var random = SampleRandom(seed: agent.seed)
        var intensity = [[Double]](repeating: [Double](repeating: 0, count: hours), count: kinds.count)

        // The concept's own arithmetic, in its order, so that seed 7 with the
        // working-day shape gives the drawn dial.
        for kind in kinds {
            for hour in 0..<hours {
                let busy = agent.profile[hour]
                var value = 0.0
                if busy > 0.04, random.next() < agent.density[kind.rawValue] * min(1, busy * 1.7) {
                    value = min(1, busy * (0.55 + 0.6 * random.next()))
                }
                if kind == .operations, busy > 0.04 {
                    value = max(value, busy * 0.7)
                }
                intensity[kind.rawValue][hour] = value
            }
        }

        // Secrets are rare. A day that drew none still touches the vault once,
        // in its first peak hour.
        let secrets = ActivityKind.secrets.rawValue
        if !intensity[secrets].contains(where: { $0 > 0 }),
           let peak = agent.profile.max(), peak > 0.04,
           let hour = agent.profile.firstIndex(of: peak) {
            intensity[secrets][hour] = 0.5
        }
        return intensity
    }

    /// How many entries each cell stands for.
    private static func counts(of intensity: [[Double]], volume: Double) -> [[Int]] {
        intensity.enumerated().map { kind, row in
            row.map { $0 > 0 ? max(1, Int(($0 * peaks[kind] * volume).rounded())) : 0 }
        }
    }

    /// The counts of a whole day as drawn, by kind and by hour of the day:
    /// what the agent gets through on a working day.
    static func drawnCounts(for agent: SampleAgent) -> [[Int]] {
        counts(of: drawnIntensity(for: agent), volume: agent.volume)
    }

    func intensity(_ kind: ActivityKind, at hour: Int) -> Double {
        intensity[kind.rawValue][hour]
    }

    /// The counts of the whole 24 hours, by kind.
    var totalCounts: [Int] {
        counts.map { $0.reduce(0, +) }
    }

    /// How many hours back from `currentHour` the last entry lies: 0 for the
    /// current hour, `nil` when the whole day is empty.
    func hoursSinceLastEntry(from currentHour: Int) -> Int? {
        (0..<Self.hours).first { back in
            let hour = (currentHour - back + Self.hours) % Self.hours
            return intensity.contains { $0[hour] > 0 }
        }
    }

    /// One more entry of `kind` in `hour`: the count goes up by one and the
    /// cell gets a little brighter.
    mutating func record(_ kind: ActivityKind, at hour: Int) {
        let row = kind.rawValue
        counts[row][hour] += 1
        recorded[row][hour] += 1
        let step = 1 / (Self.peaks[row] * volume)
        intensity[row][hour] = min(1, max(0.3, intensity[row][hour] + step))
    }
}
