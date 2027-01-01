/// One of the built-in sample agents. Every name, tool and sentence here is
/// invented: no account is connected in this build.
struct SampleAgent: Identifiable, Hashable, Sendable {
    /// A short note the agent wrote when it reached a milestone, a decision
    /// or a lesson.
    struct Note: Hashable, Sendable {
        enum Kind: Int, CaseIterable, Sendable {
            case milestone, decision, lesson

            func label(_ count: Int) -> String {
                switch self {
                case .milestone: count == 1 ? "1 milestone" : "\(count) milestones"
                case .decision: count == 1 ? "1 decision" : "\(count) decisions"
                case .lesson: count == 1 ? "1 lesson" : "\(count) lessons"
                }
            }
        }

        let kind: Kind
        let text: String
    }

    /// What the agent has stored. A plan limits each of these per agent.
    struct Inventory: Hashable, Sendable {
        let memories: Int
        let facts: Int
        let secrets: Int
    }

    /// One AI tool's share of the agent's recorded entries, in percent.
    struct ToolShare: Hashable, Sendable {
        let tool: String
        let percent: Int
    }

    let id: String
    let name: String
    /// The versions of its avatar, the oldest first. The last is today's.
    let avatar: [AvatarVersion]
    /// The AI tool the agent runs in.
    let tool: String
    /// Whether the agent is working right now.
    let isLive: Bool
    /// Turns in the current session, or in the last one for an idle agent.
    let turns: Int
    /// For a live agent: how long ago its last entry was when the app opened.
    let secondsSinceLastEntry: Int
    /// The notes of the last 24 hours, in the order they were written.
    let notes: [Note]
    let inventory: Inventory
    /// The tools the agent's entries came from in each period, by
    /// `UsagePeriod`, the largest share first.
    let toolShares: [[ToolShare]]

    // What shapes the agent's sample day (see `SampleDay`).
    let seed: UInt32
    /// How busy each hour of the day tends to be, 0 ... 1, from midnight.
    let profile: [Double]
    /// How often each kind shows up in a busy hour, by `ActivityKind`.
    let density: [Double]
    /// Scales the hourly counts.
    let volume: Double
    /// Hours without any entry before now, for an idle agent.
    let quietHours: Int
    /// What a Saturday or Sunday comes to, as a share of a working day.
    let weekendShare: Double

    func toolShares(in period: UsagePeriod) -> [ToolShare] {
        toolShares[period.rawValue]
    }
}

extension SampleAgent {
    /// The four agents of the concept.
    static let all: [SampleAgent] = [atlas, juno, pike, wren]

    private static func shares(_ pairs: (tool: String, percent: Int)...) -> [ToolShare] {
        pairs.map { ToolShare(tool: $0.tool, percent: $0.percent) }
    }

    /// The working day of the concept's dial: a morning and an afternoon peak.
    private static let workday: [Double] = [
        0.02, 0, 0, 0, 0.03, 0.05, 0.15, 0.45, 0.8, 1, 0.9, 0.75,
        0.35, 0.6, 0.95, 1, 0.55, 0.8, 0.5, 0.3, 0.55, 0.4, 0.15, 0.05,
    ]

    static let atlas = SampleAgent(
        id: "atlas",
        name: "Atlas",
        avatar: SampleAvatars.atlas,
        tool: "Claude Code",
        isLive: true,
        turns: 14,
        secondsSinceLastEntry: 8,
        notes: [
            Note(kind: .milestone, text: "Finished the wayfinding field guide."),
            Note(kind: .decision, text: "Decided all seven sections stay one tap away."),
            Note(kind: .lesson, text: "Learned that a refresh must never steal focus."),
        ],
        inventory: Inventory(memories: 7_480, facts: 1_206, secrets: 61),
        toolShares: [
            shares(("Claude Code", 74), ("Codex", 26)),
            shares(("Claude Code", 58), ("Codex", 29), ("Grok Build", 13)),
            shares(("Claude Code", 52), ("Codex", 33), ("Grok Build", 15)),
        ],
        seed: 7,
        profile: workday,
        density: [1, 0.95, 0.7, 0.45, 0.1, 0.16, 0.5],
        volume: 1,
        quietHours: 0,
        weekendShare: 0.16
    )

    /// Works late: the same day shape, five hours on.
    static let juno = SampleAgent(
        id: "juno",
        name: "Juno",
        avatar: SampleAvatars.juno,
        tool: "Codex",
        isLive: true,
        turns: 6,
        secondsSinceLastEntry: 23,
        notes: [
            Note(kind: .decision, text: "Decided the night digest goes out at six."),
            Note(kind: .decision, text: "Decided long threads open with a summary."),
            Note(kind: .lesson, text: "Learned that a quiet inbox is not an empty one."),
        ],
        inventory: Inventory(memories: 3_912, facts: 688, secrets: 24),
        toolShares: [
            shares(("Codex", 100)),
            shares(("Codex", 71), ("Claude Code", 29)),
            shares(("Codex", 66), ("Claude Code", 34)),
        ],
        seed: 119,
        profile: (0..<24).map { workday[($0 + 19) % 24] },
        density: [1, 0.9, 0.35, 0.5, 0.12, 0.5, 0.85],
        volume: 0.7,
        quietHours: 0,
        weekendShare: 0.45
    )

    /// An early riser that is done by lunch.
    static let pike = SampleAgent(
        id: "pike",
        name: "Pike",
        avatar: SampleAvatars.pike,
        tool: "Grok Build",
        isLive: false,
        turns: 31,
        secondsSinceLastEntry: 0,
        notes: [
            Note(kind: .milestone, text: "Mapped every source behind the tide tables."),
            Note(kind: .lesson, text: "Learned that two feeds disagree by a day."),
            Note(kind: .lesson, text: "Learned to trust the one with timestamps."),
        ],
        inventory: Inventory(memories: 5_105, facts: 2_340, secrets: 37),
        toolShares: [
            shares(("Grok Build", 100)),
            shares(("Grok Build", 100)),
            shares(("Grok Build", 88), ("Codex", 12)),
        ],
        seed: 28,
        profile: [
            0, 0, 0, 0, 0.1, 0.5, 0.9, 1, 0.85, 0.7, 0.8, 0.6,
            0.3, 0.1, 0.05, 0, 0, 0, 0, 0, 0, 0, 0, 0,
        ],
        density: [1, 0.7, 0.9, 0.3, 0.25, 0.1, 0.3],
        volume: 0.85,
        quietHours: 2,
        weekendShare: 0.08
    )

    /// A light user: short bursts through the day.
    static let wren = SampleAgent(
        id: "wren",
        name: "Wren",
        avatar: SampleAvatars.wren,
        tool: "Claude Code",
        isLive: false,
        turns: 9,
        secondsSinceLastEntry: 0,
        notes: [
            Note(kind: .milestone, text: "Drafted the outline for the garden journal."),
            Note(kind: .lesson, text: "Learned that short notes written at once beat long ones written late."),
        ],
        inventory: Inventory(memories: 1_264, facts: 310, secrets: 8),
        toolShares: [
            shares(("Claude Code", 100)),
            shares(("Claude Code", 64), ("Codex", 36)),
            shares(("Claude Code", 59), ("Codex", 41)),
        ],
        seed: 47,
        profile: [
            0, 0, 0, 0, 0, 0, 0.1, 0.3, 0.5, 0.35, 0.2, 0.1,
            0.05, 0.3, 0.45, 0.25, 0.1, 0.05, 0.2, 0.4, 0.3, 0.1, 0, 0,
        ],
        density: [0.9, 0.8, 0.4, 0.7, 0.05, 0.3, 0.4],
        volume: 0.5,
        quietHours: 1,
        weekendShare: 0.6
    )
}
