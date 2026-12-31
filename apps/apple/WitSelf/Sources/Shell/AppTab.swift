/// The screens of the app, in the order of their tabs.
enum AppTab: Int, CaseIterable, Identifiable, Sendable {
    case now, usage

    var id: Int { rawValue }

    /// A fixed name for the tab: for a launch argument and for tests.
    var key: String {
        switch self {
        case .now: "now"
        case .usage: "usage"
        }
    }

    var title: String {
        switch self {
        case .now: "Now"
        case .usage: "Usage"
        }
    }

    /// The name of the tab's SF Symbol.
    var symbol: String {
        switch self {
        case .now: "waveform.path.ecg"
        case .usage: "chart.bar.fill"
        }
    }
}
