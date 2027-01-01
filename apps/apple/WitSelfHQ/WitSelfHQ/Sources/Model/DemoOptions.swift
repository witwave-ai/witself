import Foundation

/// Launch arguments for tests and screenshots.
///
/// - `-WSDemoNow 2027-01-01T22:45:00Z` pins the clock to that moment.
///
/// They are read from the process's own arguments, as in the WitSelf app: the
/// user-defaults API would need a reason declared in a privacy manifest.
struct DemoOptions: Equatable, Sendable {
    var now: Date?

    /// A value that cannot be read leaves the option as it was.
    init(arguments: [String]) {
        for (name, value) in zip(arguments, arguments.dropFirst()) where name == "-WSDemoNow" {
            if let moment = try? Date(value, strategy: .iso8601) {
                now = moment
            }
        }
    }

    /// The options this launch was started with.
    static var launch: DemoOptions {
        DemoOptions(arguments: ProcessInfo.processInfo.arguments)
    }
}
