import Accessibility
import SwiftUI

/// The app's one window. It has one screen so far; the tab bar comes with the
/// second.
struct ContentView: View {
    @Environment(\.scenePhase) private var phase
    @State private var feed = ProgressFeed(source: DemoOptions.launch.source)
    /// Whether somebody asked for newer numbers and waits for the outcome.
    @State private var isAwaited = false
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
                isAwaited = true
                await feed.refresh()
                isAwaited = false
                say(feed.trouble?.title(now: options.now ?? .now) ?? "The numbers are up to date")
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
        // Who asked hears the outcome above, also when it is the same again.
        .onChange(of: feed.trouble) { _, trouble in
            if let trouble, !isAwaited {
                say(trouble.title(now: options.now ?? .now))
            }
        }
    }

    /// Tells VoiceOver, without moving its place on the screen.
    private func say(_ words: String) {
        AccessibilityNotification.Announcement(words).post()
    }
}

#Preview {
    ContentView()
        .preferredColorScheme(.dark)
}
