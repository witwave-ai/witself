import SwiftUI

/// The app's one window: the screen of the selected tab with the tab bar
/// floating over it.
///
/// Everything shown is built-in sample data. One model serves every screen,
/// so the agent chosen on one is the agent shown on the others.
struct ContentView: View {
    @State private var model: SampleModel
    @State private var tab: AppTab
    @State private var period: UsagePeriod
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.scenePhase) private var scenePhase

    init() {
        let model = SampleModel()
        _model = State(initialValue: model)
        _tab = State(initialValue: model.options.tab.flatMap { model.tabs.contains($0) ? $0 : nil } ?? .now)
        _period = State(initialValue: model.options.period ?? .week)
    }

    var body: some View {
        GeometryReader { window in
            let shell = ShellLayout(size: window.size, safeArea: window.safeAreaInsets)
            ZStack(alignment: shell.alignment) {
                screen
                    // The screens keep clear of the bar. What they scroll
                    // still passes under it.
                    .safeAreaPadding(shell.edge, shell.reserve)
                AppTabBar(tabs: model.tabs, selection: $tab, layout: shell, animates: !reduceMotion)
                    .offset(shell.offset)
            }
        }
        .background {
            Theme.background.ignoresSafeArea()
        }
        .task(id: model.dayNumber) {
            await model.run()
        }
        .onChange(of: scenePhase) { previous, phase in
            if phase == .background {
                model.didEnterBackground(at: .now)
            } else if previous == .background {
                model.willEnterForeground(at: .now)
            }
        }
    }

    /// Opens the Now screen on `agent`.
    private func show(_ agent: SampleAgent) {
        withAnimation(reduceMotion ? nil : .easeInOut(duration: 0.2)) {
            model.selectedID = agent.id
            tab = .now
        }
    }

    /// Only the selected screen exists: the others' clockwork does not run
    /// behind it.
    @ViewBuilder private var screen: some View {
        switch tab {
        case .now:
            NowScreen(model: model)
                .transition(.opacity)
        case .usage:
            UsageScreen(model: model, period: $period)
                .transition(.opacity)
        case .hub:
            HubScreen(model: model, show: show)
                .transition(.opacity)
        case .avatar:
            AvatarScreen(model: model)
                .transition(.opacity)
        case .account:
            AccountScreen(model: model, show: show)
                .transition(.opacity)
        }
    }
}

#Preview {
    ContentView()
        .preferredColorScheme(.dark)
}
