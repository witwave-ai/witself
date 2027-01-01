import SwiftUI

/// The account's agents, one row each: who it is, the AI tool it runs in and
/// whether it is working. A tap opens the agent on the Now screen.
struct AgentsCard: View {
    let agents: [SampleAgent]
    /// The account's plan, which limits how many agents it may have.
    let plan: SamplePlan
    let unit: CGFloat
    let show: (SampleAgent) -> Void

    var body: some View {
        VStack(spacing: 0) {
            CardTitle(
                title: "Agents",
                detail: "\(agents.count) of \(plan.agentLimit) on the \(plan.name) plan",
                unit: unit
            )
            .padding(.horizontal, Theme.cardInset * unit)
            .padding(.top, Theme.cardTop * unit)
            .padding(.bottom, CardTitle.gap * unit)
            ForEach(agents) { agent in
                CardDivider()
                Button {
                    show(agent)
                } label: {
                    row(agent)
                }
                .buttonStyle(CardRowStyle())
                .accessibilityLabel(agent.name)
                .accessibilityValue("\(agent.isLive ? "Working now" : "Idle"), \(agent.tool)")
                .accessibilityHint("Shows the agent on the Now screen")
                .accessibilityIdentifier("account.agent.\(agent.id)")
            }
        }
        .card(unit: unit)
        // What lights up under a finger stays inside the card's corners.
        .clipShape(RoundedRectangle(cornerRadius: Theme.cardRadius * unit, style: .continuous))
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    private func row(_ agent: SampleAgent) -> some View {
        HStack(spacing: 11 * unit) {
            AgentPortrait(portrait: agent.portrait)
                .frame(width: 32 * unit, height: 32 * unit)
            VStack(alignment: .leading, spacing: 1 * unit) {
                Text(agent.name)
                    .conceptFont(15, weight: .semibold, unit: unit, relativeTo: .subheadline)
                    .foregroundStyle(Theme.ink)
                Text(agent.tool)
                    .conceptFont(12, unit: unit, relativeTo: .caption)
                    .foregroundStyle(Theme.mute)
            }
            Spacer(minLength: 0)
            HStack(spacing: 6 * unit) {
                LiveDot(color: agent.isLive ? Theme.mint : Theme.idle, size: 6 * unit, glows: agent.isLive)
                Text(agent.isLive ? "Working now" : "Idle")
                    .conceptFont(12.5, weight: .medium, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(agent.isLive ? Theme.ink : Theme.mute)
            }
            RowMark(symbol: "chevron.right", unit: unit)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .padding(.horizontal, Theme.cardInset * unit)
        .padding(.vertical, 7 * unit)
        .frame(minHeight: max(49 * unit, 44))
    }
}

/// The small symbol at the end of a row that says what a tap does.
struct RowMark: View {
    let symbol: String
    let unit: CGFloat

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: 11 * unit, weight: .semibold))
            .foregroundStyle(Theme.faint)
            .frame(width: 12 * unit)
            .accessibilityHidden(true)
    }
}

/// The hairline between two rows of a card.
struct CardDivider: View {
    var body: some View {
        Rectangle()
            .fill(.white.opacity(0.06))
            .frame(height: 1)
            .accessibilityHidden(true)
    }
}

/// A row that can be tapped anywhere along its width and lights up under a
/// finger.
struct CardRowStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .background(.white.opacity(configuration.isPressed ? 0.07 : 0))
            .contentShape(Rectangle())
    }
}
