/// The screens of the app, in the order of their tabs.
enum AppTab: Int, CaseIterable, Identifiable, Sendable {
    case now, usage, avatar, account

    /// Whether the app has an Avatar screen. This is the one place that
    /// takes it out of the app; the UI tests that look for it go with it.
    static let hasAvatar = true

    var id: Int { rawValue }

    /// A fixed name for the tab: for a launch argument and for tests.
    var key: String {
        switch self {
        case .now: "now"
        case .usage: "usage"
        case .avatar: "avatar"
        case .account: "account"
        }
    }

    var title: String {
        switch self {
        case .now: "Now"
        case .usage: "Usage"
        case .avatar: "Avatar"
        case .account: "Account"
        }
    }

    /// The name of the tab's SF Symbol.
    var symbol: String {
        switch self {
        case .now: "waveform.path.ecg"
        case .usage: "chart.bar.fill"
        case .avatar: "face.smiling.inverse"
        case .account: "person.fill"
        }
    }
}
