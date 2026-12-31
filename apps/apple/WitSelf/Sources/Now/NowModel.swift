import Foundation
import Observation

/// What the Now screen shows: the sample agents, the local clock and each
/// agent's last 24 hours. While it runs, sample events arrive for the agents
/// that are working.
@MainActor
@Observable
final class NowModel {
    struct Session: Equatable {
        var turns: Int
        var lastEntry: Date
    }

    /// One sample entry that has just arrived for the agent on screen.
    struct SampleEvent: Equatable {
        let serial: Int
        let agentID: SampleAgent.ID
        let kind: ActivityKind
        let hour: Int
    }

    let agents: [SampleAgent]
    let options: DemoOptions
    var selectedID: SampleAgent.ID

    /// The local time as an hour of the day, 0 ..< 24, with its fraction.
    private(set) var hour: Double
    private(set) var days: [SampleAgent.ID: SampleDay] = [:]
    private(set) var sessions: [SampleAgent.ID: Session] = [:]
    private(set) var lastEvent: SampleEvent?

    @ObservationIgnored private var random = SampleRandom(seed: 0x57A6E)
    @ObservationIgnored private var serial = 0
    /// How many hours the clock has moved on since the app opened, at most a day.
    @ObservationIgnored private var hoursSinceLaunch = 0

    init(agents: [SampleAgent] = SampleAgent.all, options: DemoOptions = .launch, now: Date = .now) {
        precondition(!agents.isEmpty)
        self.agents = agents
        self.options = options
        self.selectedID = agents[0].id
        self.hour = options.pinnedHour ?? Self.localHour(at: now)
        for agent in agents {
            days[agent.id] = SampleDay(agent: agent, currentHour: Int(hour))
            sessions[agent.id] = Session(
                turns: agent.turns,
                lastEntry: now.addingTimeInterval(-Double(agent.secondsSinceLastEntry))
            )
        }
    }

    var selected: SampleAgent {
        agents.first { $0.id == selectedID } ?? agents[0]
    }

    var liveCount: Int {
        agents.count(where: \.isLive)
    }

    /// The hour of the day the clock is in, 0 ... 23.
    var currentHour: Int {
        Int(hour)
    }

    func day(for agent: SampleAgent) -> SampleDay {
        days[agent.id] ?? SampleDay(agent: agent, currentHour: currentHour, hoursSinceLaunch: hoursSinceLaunch)
    }

    func session(for agent: SampleAgent) -> Session {
        sessions[agent.id] ?? Session(turns: agent.turns, lastEntry: .now)
    }

    /// Keeps the clock and the sample events going until the task is cancelled.
    func run() async {
        await withTaskGroup(of: Void.self) { group in
            group.addTask { await self.runClock() }
            if !options.isStill {
                group.addTask { await self.runSampleEvents() }
            }
        }
    }

    private func runClock() async {
        guard options.pinnedHour == nil else { return }
        while !Task.isCancelled {
            try? await Task.sleep(for: .seconds(15))
            guard !Task.isCancelled else { return }
            advanceClock(to: .now)
        }
    }

    private func advanceClock(to date: Date) {
        let previous = currentHour
        hour = Self.localHour(at: date)
        guard currentHour != previous else { return }
        // A new hour: it starts empty today, and what was recorded stays.
        let step = (currentHour - previous + SampleDay.hours) % SampleDay.hours
        hoursSinceLaunch = min(hoursSinceLaunch + step, SampleDay.hours)
        for agent in agents {
            days[agent.id] = SampleDay(
                agent: agent,
                currentHour: currentHour,
                hoursSinceLaunch: hoursSinceLaunch,
                carrying: days[agent.id]
            )
        }
    }

    private func runSampleEvents() async {
        while !Task.isCancelled {
            let pause = 2.6 + 2.8 * random.next()
            try? await Task.sleep(for: .seconds(pause))
            guard !Task.isCancelled else { return }
            recordSampleEvents(at: .now)
        }
    }

    /// One beat: an entry for the agent on screen if it is working, and
    /// for most of the other working agents.
    private func recordSampleEvents(at date: Date) {
        for agent in agents where agent.isLive {
            if agent.id != selectedID, random.next() > 0.66 { continue }
            let kind = nextKind()
            days[agent.id]?.record(kind, at: currentHour)
            sessions[agent.id]?.lastEntry = date
            if kind == .transcripts, random.next() < 0.5 {
                sessions[agent.id]?.turns += 1
            }
            if agent.id == selectedID {
                serial += 1
                lastEvent = SampleEvent(serial: serial, agentID: agent.id, kind: kind, hour: currentHour)
            }
        }
    }

    /// Mostly operations and transcripts, now and then one of the rarer kinds.
    private func nextKind() -> ActivityKind {
        let weights: [(ActivityKind, Double)] = [
            (.operations, 0.52), (.transcripts, 0.22), (.messages, 0.08), (.facts, 0.08),
            (.memories, 0.05), (.email, 0.03), (.secrets, 0.02),
        ]
        var roll = random.next()
        for (kind, weight) in weights {
            if roll < weight { return kind }
            roll -= weight
        }
        return .operations
    }

    private static func localHour(at date: Date) -> Double {
        let parts = Calendar.current.dateComponents([.hour, .minute, .second], from: date)
        return Double(parts.hour ?? 0) + Double(parts.minute ?? 0) / 60 + Double(parts.second ?? 0) / 3600
    }
}
