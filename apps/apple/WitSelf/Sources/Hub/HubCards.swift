import SwiftUI

/// What a hub's health is made of, side by side.
struct HubHealthCard: View {
    let hub: SampleHub
    let unit: CGFloat

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(title: "Health", detail: hub.health, unit: unit)
            HStack(spacing: 8 * unit) {
                ForEach(hub.parts, id: \.self) { part in
                    HStack(spacing: 7 * unit) {
                        LiveDot(color: hub.kind.color, size: 7 * unit)
                            .accessibilityHidden(true)
                        Text(part)
                            .conceptFont(13.5, weight: .semibold, unit: unit, relativeTo: .footnote)
                            .foregroundStyle(Theme.ink)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .lineLimit(1)
            .minimumScaleFactor(0.7)
            .padding(.top, CardTitle.gap * unit)
        }
        .padding(.horizontal, Theme.cardInset * unit)
        .padding(.vertical, Theme.cardTop * unit)
        .card(unit: unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .combine)
        .accessibilityRemoveTraits(.isHeader)
        .accessibilityIdentifier("hub.health")
    }
}

/// What the hub holds, where, and how it stands.
struct HubFactsCard: View {
    let hub: SampleHub
    let agents: [SampleAgent]
    let plan: SamplePlan
    let today: CalendarDay
    let unit: CGFloat

    var body: some View {
        let facts = hub.facts(agents: agents, today: today)
        VStack(spacing: 0) {
            CardTitle(title: title, detail: detail, unit: unit)
                .padding(.bottom, 4 * unit)
            ForEach(facts) { fact in
                if fact != facts.first {
                    CardDivider()
                }
                HStack(alignment: .firstTextBaseline, spacing: 12 * unit) {
                    Text(fact.name)
                        .conceptFont(13.5, unit: unit, relativeTo: .footnote)
                        .foregroundStyle(Theme.mute)
                        .lineLimit(1)
                        .layoutPriority(1)
                    Spacer(minLength: 0)
                    Text(fact.value)
                        .conceptFont(13.5, weight: .semibold, unit: unit, relativeTo: .footnote)
                        .monospacedDigit()
                        .foregroundStyle(Theme.softInk)
                        .multilineTextAlignment(.trailing)
                        // Large text in a narrow column: none of it may
                        // be cut off.
                        .lineLimit(2)
                }
                .minimumScaleFactor(0.7)
                .padding(.vertical, 7 * unit)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(fact.name)
                .accessibilityValue(fact.value)
            }
        }
        .padding(.horizontal, Theme.cardInset * unit)
        .padding(.top, Theme.cardTop * unit)
        .padding(.bottom, 7 * unit)
        .card(unit: unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("hub.facts")
    }

    /// A managed hub is shared: only a part of it is this account's.
    private var title: String {
        switch hub.kind {
        case .local: "This hub"
        case .managed: "Your part"
        }
    }

    private var detail: String {
        switch hub.kind {
        case .local: agents.count == 1 ? "1 agent" : "\(agents.count) agents"
        case .managed: "\(plan.name) plan"
        }
    }
}
