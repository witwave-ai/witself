/// The screens of the app, in the order of their tabs.
enum AppTab: Int, CaseIterable, Identifiable, Sendable {
    case now, usage, hub, avatar, account

    /// Whether the app has a Hub screen and an Avatar screen. This is the one
    /// place that takes either out of the app; the UI tests that look for it
    /// go with it.
    static let hasHub = true
    static let hasAvatar = true

    var id: Int { rawValue }

    /// A fixed name for the tab: for a launch argument and for tests.
    var key: String {
        switch self {
        case .now: "now"
        case .usage: "usage"
        case .hub: "hub"
        case .avatar: "avatar"
        case .account: "account"
        }
    }

    var title: String {
        switch self {
        case .now: "Now"
        case .usage: "Usage"
        case .hub: "Hub"
        case .avatar: "Avatar"
        case .account: "Account"
        }
    }

    /// The name of the tab's SF Symbol.
    var symbol: String {
        switch self {
        case .now: "waveform.path.ecg"
        case .usage: "chart.bar.fill"
        case .hub: "point.3.filled.connected.trianglepath.dotted"
        case .avatar: "face.smiling.inverse"
        case .account: "person.fill"
        }
    }
}
