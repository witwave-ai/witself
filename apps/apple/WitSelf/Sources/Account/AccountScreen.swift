import SwiftUI

/// The Account screen: where the data on screen lives, the account's agents,
/// and the pages about the app, with its version under them.
/// Everything shown is built-in sample data: no account is connected.
struct AccountScreen: View {
    let model: SampleModel
    /// Opens the Now screen on an agent.
    let show: (SampleAgent) -> Void

    var body: some View {
        GeometryReader { window in
            let layout = PageLayout(
                size: window.size,
                safeAreaTop: window.safeAreaInsets.top,
                columnHeight: 660,
                wideHeight: 392
            )
            ZStack(alignment: .top) {
                StageBackground(showsGrid: layout.showsGrid)
                ScrollView(.vertical) {
                    FittedPage(height: window.size.height, startsAtTop: layout.startsAtTop) {
                        if layout.isWide {
                            columns(layout)
                        } else {
                            column(layout)
                        }
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
                .scrollIndicators(.hidden)
                .scrollClipDisabled()
                StatusBarShade(height: window.safeAreaInsets.top)
            }
        }
        // As on the other screens: no larger than this.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
    }

    // MARK: Arrangements

    private func column(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            header(unit)
                .padding(.leading, 2 * unit)
            DataHomeCard(unit: unit)
                .padding(.top, 12 * unit)
            agentsCaption(unit)
                .padding(.top, 18 * unit)
            agentsCard(unit)
                .padding(.top, 6 * unit)
            AboutCard(unit: unit)
                .padding(.top, 14 * unit)
            VersionLabel(unit: unit)
                .padding(.top, 16 * unit)
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    /// Two columns under one header: the agents on the left, the rest on
    /// the right.
    private func columns(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            header(unit)
            HStack(alignment: .top, spacing: layout.columnGap) {
                VStack(spacing: 0) {
                    agentsCaption(unit)
                    agentsCard(unit)
                        .padding(.top, 6 * unit)
                }
                .frame(width: layout.columnWidth)
                VStack(spacing: 0) {
                    // Keeps the two columns' cards level.
                    agentsCaption(unit)
                        .hidden()
                    DataHomeCard(unit: unit)
                        .padding(.top, 6 * unit)
                    AboutCard(unit: unit)
                        .padding(.top, 10 * unit)
                    VersionLabel(unit: unit)
                        .padding(.top, 14 * unit)
                }
                .frame(width: layout.columnWidth)
            }
            .padding(.top, 10 * unit)
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    // MARK: Parts

    private func header(_ unit: CGFloat) -> some View {
        HStack(spacing: 0) {
            ScreenTitle(title: "Account", identifier: "account.title", unit: unit)
            Spacer(minLength: 0)
        }
    }

    private func agentsCaption(_ unit: CGFloat) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
            Text("AGENTS")
                .cardLabel(unit: unit)
                .accessibilityLabel("Agents")
                .accessibilityAddTraits(.isHeader)
            Spacer(minLength: 0)
            Text("\(model.agents.count) of \(model.plan.agentLimit) on the \(model.plan.name) plan")
                .conceptFont(11.5, unit: unit, relativeTo: .caption)
                .foregroundStyle(Theme.mute)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .padding(.horizontal, 4 * unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    private func agentsCard(_ unit: CGFloat) -> some View {
        AgentsCard(agents: model.agents, unit: unit, show: show)
    }
}

#Preview("Account") {
    AccountScreen(model: SampleModel(), show: { _ in })
        .preferredColorScheme(.dark)
}
