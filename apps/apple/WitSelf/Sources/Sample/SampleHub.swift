/// One of the built-in sample hubs, one of each kind. Both hold the four
/// sample agents, so that the two kinds can be compared; a real account
/// lives in one hub.
struct SampleHub: Identifiable, Equatable, Sendable {
    /// One line of what there is to know about a hub.
    struct Fact: Identifiable, Equatable, Sendable {
        let name: String
        let value: String

        var id: String { name }
    }

    let kind: HubKind
    let name: String
    /// What follows the kind under the name.
    let note: String
    /// What its health is made of. All of it is well in the sample.
    let parts: [String]
    /// The state of the parts together.
    let health: String

    var id: HubKind { kind }

    /// What the hub holds of `agents`, and where.
    func facts(agents: [SampleAgent], today: CalendarDay) -> [Fact] {
        let memories = agents.reduce(0) { $0 + $1.inventory.memories }.formatted()
        let facts = agents.reduce(0) { $0 + $1.inventory.facts }.formatted()
        let stored = Fact(name: "Holds", value: "\(memories) memories · \(facts) facts")
        switch kind {
        case .local:
            let checkpoint = today.adding(days: -3).monthAndDay(short: true)
            return [
                stored,
                Fact(name: "Your data", value: "kept on \(name)"),
                // A checkpoint is no backup: it goes with the disk. It is
                // taken while the hub stands still, so the hub has been
                // running since.
                Fact(name: "Last checkpoint", value: "\(checkpoint), on the same disk"),
                Fact(name: "Software", value: "up to date"),
            ]
        case .managed:
            return [
                stored,
                Fact(name: "Your data", value: "in \(name), US East"),
                Fact(name: "Reached from", value: "anywhere, signed in"),
                Fact(name: "Account", value: "active"),
            ]
        }
    }
}

extension SampleHub {
    static let all: [SampleHub] = [studioMac, newYork]

    static let studioMac = SampleHub(
        kind: .local,
        name: "Studio Mac",
        note: "running for 3 days",
        parts: ["Server", "Worker", "Database"],
        health: "all parts ready"
    )

    static let newYork = SampleHub(
        kind: .managed,
        name: "New York",
        note: "run by WitSelf",
        parts: ["Reachable", "Up to date"],
        health: "checked 2 minutes ago"
    )
}
