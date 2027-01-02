import Foundation
import Observation

/// What the screens show: the sample agents, the local clock and day, and
/// each agent's last 24 hours. While it runs, sample events arrive for the
/// agents that are working. One model serves every screen, so the agent
/// chosen on one is the agent shown on the others.
///
/// A sample day lasts while the app stays on screen. When the app comes back
/// after more than a minute away, in the background or not running at all,
/// a fresh day starts, as a launch at that moment would show: the hours
/// that passed meanwhile would otherwise all stand empty.
@MainActor
@Observable
final class SampleModel {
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
    /// The hubs there are to look at; at least one.
    let hubs: [SampleHub]
    let plan: SamplePlan
    let options: DemoOptions
    var selectedID: SampleAgent.ID
    var selectedHubID: SampleHub.ID

    /// The local time as an hour of the day, 0 ..< 24, with its fraction.
    private(set) var hour: Double
    /// The local day.
    private(set) var today: CalendarDay
    private(set) var days: [SampleAgent.ID: SampleDay] = [:]
    private(set) var sessions: [SampleAgent.ID: Session] = [:]
    private(set) var lastEvent: SampleEvent?
    /// Counts the sample days started since launch. `run()` serves one of
    /// them; the screen calls it again when this changes.
    private(set) var dayNumber = 0

    /// The longest absence, in seconds, after which the sample day goes on.
    private static let longestAbsence: TimeInterval = 60
    private static let eventSeed: UInt32 = 0x57A6E

    @ObservationIgnored private var random = SampleRandom(seed: SampleModel.eventSeed)
    @ObservationIgnored private var serial = 0
    /// How many hours the clock has moved on since the sample day started,
    /// at most a day.
    @ObservationIgnored private var hoursSinceLaunch = 0
    /// When the clock was last read with the app on screen.
    @ObservationIgnored private var lastLook: Date
    @ObservationIgnored private var isInBackground = false

    init(
        agents: [SampleAgent] = SampleAgent.all,
        hubs: [SampleHub] = SampleHub.all,
        plan: SamplePlan = .professional,
        options: DemoOptions = .launch,
        now: Date = .now
    ) {
        precondition(!agents.isEmpty && !hubs.isEmpty)
        self.agents = agents
        self.hubs = hubs
        self.plan = plan
        self.options = options
        self.selectedID = agents.first { $0.id == options.agentID }?.id ?? agents[0].id
        self.selectedHubID = hubs.first { $0.id == options.hubKind }?.id ?? hubs[0].id
        self.hour = options.pinnedHour ?? Self.localHour(at: now)
        self.today = options.pinnedDay ?? CalendarDay(now)
        self.lastLook = now
        openSampleDay(at: now)
    }

    var selected: SampleAgent {
        agents.first { $0.id == selectedID } ?? agents[0]
    }

    var selectedHub: SampleHub {
        hubs.first { $0.id == selectedHubID } ?? hubs[0]
    }

    /// The screens the app has, in the order of their tabs.
    var tabs: [AppTab] {
        AppTab.allCases.filter { tab in
            switch tab {
            case .hub: options.hasHub
            case .avatar: options.hasAvatar
            case .now, .usage, .account: true
            }
        }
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

    /// The agent's activity over `period`, bar by bar.
    func usage(for agent: SampleAgent, in period: UsagePeriod) -> SampleUsage {
        SampleUsage(agent: agent, day: day(for: agent), period: period, currentHour: currentHour, today: today)
    }

    /// Keeps the clock and the sample events going until the task is
    /// cancelled or a fresh sample day has started.
    func run() async {
        let day = dayNumber
        await withTaskGroup(of: Void.self) { group in
            group.addTask { await self.runClock(for: day) }
            if !options.isStill {
                group.addTask { await self.runSampleEvents(for: day) }
            }
        }
    }

    // MARK: The clock

    /// The app has left the screen.
    func didEnterBackground(at date: Date) {
        guard !isInBackground else { return }
        readClock(at: date)
        isInBackground = true
    }

    /// The app is coming back on screen.
    func willEnterForeground(at date: Date) {
        guard isInBackground else { return }
        isInBackground = false
        readClock(at: date)
    }

    /// The regular look at the clock. It counts only while the app is on
    /// screen, so that time in the background shows as an absence.
    func clockTicked(at date: Date) {
        guard !isInBackground else { return }
        readClock(at: date)
    }

    private func runClock(for day: Int) async {
        guard options.pinnedHour == nil else { return }
        while true {
            try? await Task.sleep(for: .seconds(15))
            guard !Task.isCancelled, day == dayNumber else { return }
            clockTicked(at: .now)
        }
    }

    /// Brings the clock up to date. More than a minute since the last look
    /// means the app was away, and a fresh sample day starts. A pinned
    /// clock stays as it is.
    private func readClock(at date: Date) {
        guard options.pinnedHour == nil else { return }
        if date.timeIntervalSince(lastLook) > Self.longestAbsence {
            startSampleDay(at: date)
        } else {
            advanceClock(to: date)
        }
        lastLook = date
    }

    /// Starts the sample day again as a launch at `date` would, for the
    /// agent already on screen: nothing recorded is kept, the sessions and
    /// the sample events begin again.
    private func startSampleDay(at date: Date) {
        hour = Self.localHour(at: date)
        today = options.pinnedDay ?? CalendarDay(date)
        hoursSinceLaunch = 0
        random = SampleRandom(seed: Self.eventSeed)
        serial = 0
        lastEvent = nil
        openSampleDay(at: date)
        dayNumber += 1
    }

    /// Each agent's day and session as they are when the app opens at `date`.
    private func openSampleDay(at date: Date) {
        for agent in agents {
            days[agent.id] = SampleDay(agent: agent, currentHour: currentHour)
            sessions[agent.id] = Session(
                turns: agent.turns,
                lastEntry: date.addingTimeInterval(-Double(agent.secondsSinceLastEntry))
            )
        }
    }

    private func advanceClock(to date: Date) {
        let previous = currentHour
        hour = Self.localHour(at: date)
        today = options.pinnedDay ?? CalendarDay(date)
        guard currentHour != previous else { return }
        // A new hour: it starts empty, and what was recorded stays.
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

    // MARK: Sample events

    private func runSampleEvents(for day: Int) async {
        while true {
            let pause = 2.6 + 2.8 * random.next()
            try? await Task.sleep(for: .seconds(pause))
            guard !Task.isCancelled, day == dayNumber else { return }
            recordSampleEvents(at: .now)
        }
    }

    /// One beat: an entry for the agent on screen if it is working, and
    /// for most of the other working agents.
    func recordSampleEvents(at date: Date) {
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
