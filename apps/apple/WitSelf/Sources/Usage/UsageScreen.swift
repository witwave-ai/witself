import SwiftUI

/// The Usage screen: one agent at a time over 24 hours, 7 days or 31 days.
/// The plan and how much of it is used, the activity of each kind as a row
/// of bars, and the AI tools the entries came from.
/// Everything shown is built-in sample data.
struct UsageScreen: View {
    let model: SampleModel
    @Binding var period: UsagePeriod
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    /// The agent on screen. Choosing another here chooses it on the Now
    /// screen as well.
    private var selection: Binding<SampleAgent.ID> {
        Binding {
            model.selectedID
        } set: { id in
            withAnimation(reduceMotion ? nil : .easeInOut(duration: 0.28)) {
                model.selectedID = id
            }
        }
    }

    var body: some View {
        GeometryReader { window in
            let layout = UsageLayout(size: window.size, safeAreaTop: window.safeAreaInsets.top)
            ZStack(alignment: .top) {
                StageBackground(showsGrid: layout.showsGrid)
                // An overlay, so that the glow, which is wider than a phone,
                // takes no part in the layout.
                Color.clear
                    .overlay(alignment: .topLeading) {
                        UsageGlow()
                            .frame(width: 520 * layout.unit, height: 420 * layout.unit)
                            .offset(x: -120 * layout.unit, y: -40 * layout.unit - window.safeAreaInsets.top)
                    }
                    .allowsHitTesting(false)
                ScrollView(.vertical) {
                    FittedPage(height: window.size.height, startsAtTop: layout.startsAtTop) {
                        Group {
                            if layout.isWide {
                                columns(layout)
                            } else {
                                column(layout)
                            }
                        }
                        // As on the Now screen: a fresh sample day is put
                        // up whole, and no number rolls over from the old
                        // one.
                        .id(model.dayNumber)
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
                .scrollIndicators(.hidden)
                .scrollClipDisabled()
                StatusBarShade(height: window.safeAreaInsets.top)
            }
        }
        // As on the Now screen: no larger than this.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
    }

    // MARK: Arrangements

    /// One column, as drawn in the concept, with the version under it.
    private func column(_ layout: UsageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            HStack(spacing: 8 * unit) {
                UsageTitle(unit: unit)
                Spacer(minLength: 0)
                agentMenu(unit)
            }
            .fixedSize(horizontal: false, vertical: true)
            .padding(.leading, 2 * unit)
            periodControl(unit)
                .padding(.top, 9 * unit)
            planCard(unit)
                .padding(.top, 10 * unit)
            activityCaption(unit)
                .padding(.top, 13 * unit)
            activityCard(layout)
                .padding(.top, 5 * unit)
            toolCard(unit)
                .padding(.top, 10 * unit)
            versionLabel(unit)
                .padding(.top, 16 * unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    /// Two columns under one header: the activity on the left, the plan and
    /// the tools on the right.
    private func columns(_ layout: UsageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            HStack(spacing: 14 * unit) {
                UsageTitle(unit: unit)
                Spacer(minLength: 0)
                periodControl(unit)
                    .frame(width: min(320 * unit, layout.contentWidth * 0.42))
                agentMenu(unit)
            }
            .fixedSize(horizontal: false, vertical: true)
            HStack(alignment: .top, spacing: layout.columnGap) {
                VStack(spacing: 0) {
                    activityCaption(unit)
                    activityCard(layout)
                        .padding(.top, 5 * unit)
                }
                .frame(width: layout.columnWidth)
                VStack(spacing: 0) {
                    // Keeps the two columns' cards level.
                    activityCaption(unit)
                        .hidden()
                    planCard(unit)
                        .padding(.top, 5 * unit)
                    toolCard(unit)
                        .padding(.top, 10 * unit)
                    versionLabel(unit)
                        .padding(.top, 14 * unit)
                }
                .frame(width: layout.columnWidth)
            }
            .padding(.top, 10 * unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    // MARK: Parts

    // Each part but the activity card keeps its own height: text that may
    // shrink to fit a narrow width would otherwise be squeezed by the stack
    // where the screen is short. The activity card's rows give way instead.

    private func agentMenu(_ unit: CGFloat) -> some View {
        AgentMenu(agents: model.agents, selection: selection, unit: unit)
    }

    private func periodControl(_ unit: CGFloat) -> some View {
        PeriodControl(selection: $period, unit: unit, animates: !reduceMotion)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func planCard(_ unit: CGFloat) -> some View {
        PlanCard(
            plan: model.plan,
            agent: model.selected,
            agentCount: model.agents.count,
            today: model.today,
            unit: unit
        )
        .fixedSize(horizontal: false, vertical: true)
    }

    private func activityCaption(_ unit: CGFloat) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
            Text("ACTIVITY")
                .cardLabel(unit: unit)
                .accessibilityLabel("Activity")
                .accessibilityAddTraits(.isHeader)
            Spacer(minLength: 0)
            Text("each kind on its own scale")
                .conceptFont(11.5, unit: unit, relativeTo: .caption)
                .foregroundStyle(Theme.mute)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .padding(.horizontal, 4 * unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .fixedSize(horizontal: false, vertical: true)
    }

    private func activityCard(_ layout: UsageLayout) -> some View {
        let agent = model.selected
        return ActivityCard(
            usage: model.usage(for: agent, in: period),
            period: period,
            currentHour: model.currentHour,
            today: model.today,
            unit: layout.unit,
            // What a row's name and total leave of the card's width: 121
            // points in the concept's 350.
            barsWidth: layout.columnWidth - 229 * layout.unit,
            rolls: !reduceMotion
        )
    }

    private func toolCard(_ unit: CGFloat) -> some View {
        ToolShareCard(shares: model.selected.toolShares(in: period), unit: unit)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func versionLabel(_ unit: CGFloat) -> some View {
        VersionLabel(unit: unit)
            .fixedSize(horizontal: false, vertical: true)
    }
}

#Preview("Usage") {
    UsageScreen(model: SampleModel(), period: .constant(.week))
        .preferredColorScheme(.dark)
}
