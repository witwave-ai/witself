import SwiftUI

/// The Account screen: where the data on screen lives, the account's agents,
/// and the pages about the app, with its version.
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
                .padding(.top, 10 * unit)
            agentsCard(unit)
                .padding(.top, 10 * unit)
            AboutCard(unit: unit)
                .padding(.top, 10 * unit)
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
                agentsCard(unit)
                    .frame(width: layout.columnWidth)
                VStack(spacing: 0) {
                    DataHomeCard(unit: unit)
                    AboutCard(unit: unit)
                        .padding(.top, 10 * unit)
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

    private func agentsCard(_ unit: CGFloat) -> some View {
        AgentsCard(agents: model.agents, plan: model.plan, unit: unit, show: show)
    }
}

#Preview("Account") {
    AccountScreen(model: SampleModel(), show: { _ in })
        .preferredColorScheme(.dark)
}
