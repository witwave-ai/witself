import SwiftUI

/// The Hub screen: what the account runs on, and how it is doing. A local
/// hub runs on a computer of one's own, a managed hub is run by Witself;
/// both look the same here. There is nothing to change, it only shows.
/// Everything shown is built-in sample data.
struct HubScreen: View {
    let model: SampleModel
    /// Opens the Now screen on an agent.
    let show: (SampleAgent) -> Void
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    private var selection: Binding<SampleHub.ID> {
        Binding {
            model.selectedHubID
        } set: { id in
            withAnimation(reduceMotion ? nil : .snappy(duration: 0.45)) {
                model.selectedHubID = id
            }
        }
    }

    var body: some View {
        GeometryReader { window in
            let layout = PageLayout(
                size: window.size,
                safeAreaTop: window.safeAreaInsets.top,
                columnHeight: 690,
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
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
    }

    // MARK: Arrangements

    /// One column: the stage takes the room the cards leave it.
    private func column(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            header(unit)
                .padding(.leading, 2 * unit)
            stage(unit)
                .padding(.top, 6 * unit)
            cards(unit)
                .padding(.top, 14 * unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    /// Two columns under one header: the stage on the left, the cards on
    /// the right.
    private func columns(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            header(unit)
            HStack(alignment: .center, spacing: layout.columnGap) {
                stage(unit)
                    .frame(width: layout.columnWidth)
                cards(unit)
                    .frame(width: layout.columnWidth)
            }
            .padding(.top, 6 * unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    // MARK: Parts

    private func header(_ unit: CGFloat) -> some View {
        HStack(spacing: 8 * unit) {
            ScreenTitle(title: "Hub", identifier: "hub.title", unit: unit)
            Spacer(minLength: 0)
            // With one hub there is nothing to choose.
            if model.hubs.count > 1 {
                PillMenu(
                    title: "Hub",
                    choices: model.hubs.map(\.id),
                    selection: selection,
                    identifier: "hub.menu",
                    unit: unit,
                    name: { id in model.hubs.first { $0.id == id }?.name ?? "" },
                    mark: { HubMark(kind: model.selectedHubID, unit: unit) }
                )
            }
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    private func stage(_ unit: CGFloat) -> some View {
        let hub = model.selectedHub
        return VStack(spacing: 0) {
            HubStage(hub: hub, agents: model.agents, moves: !reduceMotion && !model.options.isStill, show: show)
                .id(hub.id)
                .transition(.scale(scale: 0.86).combined(with: .opacity))
                .frame(
                    minHeight: 220 * unit,
                    idealHeight: 220 * unit,
                    maxHeight: 336 * unit
                )
                .accessibilityElement(children: .contain)
                .accessibilityLabel("\(hub.name) and its agents")
                .accessibilityIdentifier("hub.stage")
                .background {
                    DialGlow(color: hub.kind.color)
                        .frame(width: 530 * unit, height: 470 * unit)
                }
            VStack(spacing: 2 * unit) {
                Text(hub.name)
                    .conceptFont(23, weight: .bold, unit: unit, relativeTo: .title2)
                    .foregroundStyle(Theme.ink)
                Text("\(Text(hub.kind.title).fontWeight(.semibold).foregroundStyle(hub.kind.color)) · \(hub.note)")
                    .conceptFont(13.5, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(Theme.mute)
            }
            .lineLimit(1)
            .minimumScaleFactor(0.7)
            .fixedSize(horizontal: false, vertical: true)
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("hub.name")
            .padding(.top, 6 * unit)
        }
    }

    private func cards(_ unit: CGFloat) -> some View {
        VStack(spacing: 10 * unit) {
            HubHealthCard(hub: model.selectedHub, unit: unit)
            HubFactsCard(
                hub: model.selectedHub,
                agents: model.agents,
                plan: model.plan,
                today: model.today,
                unit: unit
            )
        }
        .fixedSize(horizontal: false, vertical: true)
    }
}

/// The small round picture of a hub: the symbol of what it runs on.
private struct HubMark: View {
    let kind: HubKind
    let unit: CGFloat

    var body: some View {
        Image(systemName: kind.symbol)
            .font(.system(size: 10 * unit, weight: .semibold))
            .foregroundStyle(kind.color)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(kind.color.opacity(0.18), in: Circle())
            .accessibilityHidden(true)
    }
}

#Preview("Hub") {
    HubScreen(model: SampleModel(), show: { _ in })
        .preferredColorScheme(.dark)
}
