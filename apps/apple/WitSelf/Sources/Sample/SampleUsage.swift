/// What the Usage screen charts for one agent over one period: a row of
/// bars for each kind of activity.
///
/// The 24 hours are the Now screen's, hour by hour. The longer periods count
/// local days. Today is those hours since midnight and yesterday holds the
/// rest of them, so the two screens never disagree. The days before are
/// drawn from the agent's seed and the date: they are the same at every
/// launch, quieter at weekends, and a day keeps its numbers as it gets
/// older.
struct SampleUsage: Equatable, Sendable {
    /// Entries per bar, oldest first, by `ActivityKind`. The last bar is the
    /// hour or the day the clock is in.
    let bars: [[Int]]

    /// The entries of the whole period, by `ActivityKind`.
    var totals: [Int] {
        bars.map { $0.reduce(0, +) }
    }

    /// - Parameters:
    ///   - day: the agent's last 24 hours, as the Now screen shows them.
    ///   - currentHour: the local hour of the day, 0 ... 23.
    ///   - today: the local day.
    init(agent: SampleAgent, day: SampleDay, period: UsagePeriod, currentHour: Int, today: CalendarDay) {
        let kinds = ActivityKind.allCases.map(\.rawValue)
        guard period != .day else {
            bars = kinds.map { kind in
                (1...SampleDay.hours).map { day.counts[kind][(currentHour + $0) % SampleDay.hours] }
            }
            return
        }

        let drawn = SampleDay.drawnCounts(for: agent)
        var bars = [[Int]](repeating: [], count: kinds.count)
        for daysAgo in (0..<period.barCount).reversed() {
            let values: [Int]
            switch daysAgo {
            case 0:
                values = kinds.map { day.counts[$0][...currentHour].reduce(0, +) }
            case 1:
                // Its late hours are still on the dial. Its early hours have
                // left it: they are drawn as a whole day before it is, so
                // that at midnight the day keeps its numbers.
                let date = today.adding(days: -1)
                var random = Self.random(for: agent, on: date)
                let share = Self.share(of: date, for: agent, random: &random)
                values = kinds.map { kind in
                    let early = Double(drawn[kind][...currentHour].reduce(0, +))
                    let late = day.counts[kind][(currentHour + 1)...].reduce(0, +)
                    return late + Int((early * share * (0.85 + 0.3 * random.next())).rounded())
                }
            default:
                let date = today.adding(days: -daysAgo)
                var random = Self.random(for: agent, on: date)
                let share = Self.share(of: date, for: agent, random: &random)
                values = kinds.map { kind in
                    let whole = Double(drawn[kind].reduce(0, +))
                    return Int((whole * share * (0.85 + 0.3 * random.next())).rounded())
                }
            }
            for kind in kinds {
                bars[kind].append(values[kind])
            }
        }
        self.bars = bars
    }

    /// How much of the agent's drawn day a past day has: a working day a
    /// little more or less, a day of the weekend much less.
    private static func share(of date: CalendarDay, for agent: SampleAgent, random: inout SampleRandom) -> Double {
        date.isWeekend
            ? agent.weekendShare * (0.6 + 0.8 * random.next())
            : 0.7 + 0.6 * random.next()
    }

    /// The generator for one agent's past day: the same for a date whenever
    /// it is asked for.
    private static func random(for agent: SampleAgent, on date: CalendarDay) -> SampleRandom {
        let stamp = UInt32(date.year * 10_000 + date.month * 100 + date.day)
        return SampleRandom(seed: agent.seed &* 0x9E37_79B1 &+ stamp &* 0x85EB_CA6B)
    }
}
