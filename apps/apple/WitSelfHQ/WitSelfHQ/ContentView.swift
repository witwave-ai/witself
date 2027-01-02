import Accessibility
import SwiftUI

/// The app's one window. It has one screen so far; the tab bar comes with the
/// second.
struct ContentView: View {
    @Environment(\.scenePhase) private var phase
    @State private var feed = ProgressFeed(source: DemoOptions.launch.source)
    private let options = DemoOptions.launch

    var body: some View {
        // The words for a moment, such as "today", follow the clock.
        TimelineView(.everyMinute) { clock in
            ProgressScreen(
                report: feed.report,
                now: options.now ?? clock.date,
                isChecking: feed.isChecking,
                trouble: feed.trouble,
                checkedAt: feed.checkedAt
            ) {
                await feed.refresh()
            }
        }
        .background {
            Theme.background.ignoresSafeArea()
        }
        // On screen it stays current; in the background it asks nobody.
        .task(id: phase == .background) {
            guard phase != .background else { return }
            await feed.stayCurrent()
        }
        .task(id: phase == .background) {
            guard phase != .background else { return }
            await feed.followConnection()
        }
        .onChange(of: phase) {
            if phase == .background {
                feed.pause()
            }
        }
        .onChange(of: feed.trouble) { _, trouble in
            if let trouble {
                AccessibilityNotification.Announcement(trouble.title(now: options.now ?? .now)).post()
            }
        }
    }
}

#Preview {
    ContentView()
        .preferredColorScheme(.dark)
}
