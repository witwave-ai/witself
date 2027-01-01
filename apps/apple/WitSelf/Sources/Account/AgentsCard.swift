import SwiftUI

/// The account's agents, one row each: who it is, the AI tool it runs in and
/// whether it is working. A tap opens the agent on the Now screen.
struct AgentsCard: View {
    let agents: [SampleAgent]
    let unit: CGFloat
    let show: (SampleAgent) -> Void

    var body: some View {
        VStack(spacing: 0) {
            ForEach(agents) { agent in
                if agent.id != agents.first?.id {
                    CardDivider()
                }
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
        .glassCard(cornerRadius: 22 * unit)
        .clipShape(RoundedRectangle(cornerRadius: 22 * unit, style: .continuous))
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
        .padding(.horizontal, 16 * unit)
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
