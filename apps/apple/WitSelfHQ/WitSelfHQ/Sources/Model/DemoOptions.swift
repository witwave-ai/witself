import Foundation

/// Launch arguments for tests and screenshots.
///
/// - `-WSDemoNow 2027-01-01T22:45:00Z` pins the clock to that moment.
/// - `-WSDemoFeed off` asks nobody for newer numbers. `arrives` and
///   `recovers` rehearse an answer, `offline`, `slow`, `unavailable`,
///   `damaged`, `needs-update` and `old` a trouble, all without a network. In a
///   debug build an `https` address is asked instead of GitHub's.
///
/// They are read from the process's own arguments, as in the WitSelf app: the
/// user-defaults API would need a reason declared in a privacy manifest.
struct DemoOptions: Equatable, Sendable {
    var now: Date?
    var source = ProgressSource.gitHub

    /// A value that cannot be read leaves the option as it was.
    init(arguments: [String]) {
        for (name, value) in zip(arguments, arguments.dropFirst()) {
            switch name {
            case "-WSDemoNow":
                now = (try? Date(value, strategy: .iso8601)) ?? now
            case "-WSDemoFeed":
                source = Self.source(value) ?? source
            default:
                break
            }
        }
    }

    private static func source(_ name: String) -> ProgressSource? {
        switch name {
        case "off": return ProgressSource.none
        case "arrives": return .rehearsal(.arrives)
        case "recovers": return .rehearsal(.recovers)
        case "offline": return .rehearsal(.fails(.notConnectedToInternet))
        case "slow": return .rehearsal(.fails(.timedOut))
        case "unavailable": return .rehearsal(.fails(.cannotFindHost))
        case "damaged": return .rehearsal(.damaged)
        case "needs-update": return .rehearsal(.needsUpdate)
        case "old": return .rehearsal(.old)
        default:
            #if DEBUG
            if let address = URL(string: name), address.scheme == "https" {
                return .live(address)
            }
            #endif
            return nil
        }
    }

    /// The options this launch was started with.
    static var launch: DemoOptions {
        DemoOptions(arguments: ProcessInfo.processInfo.arguments)
    }
}
