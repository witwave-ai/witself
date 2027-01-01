import SwiftUI

/// The app's one window. It has one screen so far; the tab bar comes with the
/// second.
struct ContentView: View {
    private let report = ProgressReport.bundled
    private let options = DemoOptions.launch

    var body: some View {
        // The words for a moment, such as "today", follow the clock.
        TimelineView(.everyMinute) { clock in
            ProgressScreen(report: report, now: options.now ?? clock.date)
        }
        .background {
            Theme.background.ignoresSafeArea()
        }
    }
}

#Preview {
    ContentView()
        .preferredColorScheme(.dark)
}
