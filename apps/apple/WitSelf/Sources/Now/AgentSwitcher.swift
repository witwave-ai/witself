import SwiftUI

/// The row of agents under the brand row. Tapping one selects it.
struct AgentSwitcher: View {
    let agents: [SampleAgent]
    let selectedID: SampleAgent.ID
    let unit: CGFloat
    let select: (SampleAgent) -> Void

    var body: some View {
        HStack(spacing: 16 * unit) {
            ForEach(agents) { agent in
                let isSelected = agent.id == selectedID
                Button {
                    select(agent)
                } label: {
                    badge(agent, isSelected: isSelected)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(agent.name)
                .accessibilityValue(agent.isLive ? "Working now" : "Idle")
                .accessibilityAddTraits(isSelected ? .isSelected : [])
            }
        }
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    private func badge(_ agent: SampleAgent, isSelected: Bool) -> some View {
        VStack(spacing: 6 * unit) {
            AgentPortrait(portrait: agent.portrait)
                .frame(width: 40 * unit, height: 40 * unit)
                .background {
                    // The selected agent: a mint ring a hair off the picture, and a glow.
                    ZStack {
                        Circle()
                            .fill(Theme.mint.opacity(0.55))
                            .blur(radius: 9 * unit)
                        Circle()
                            .fill(Theme.background)
                            .padding(-2 * unit)
                        Circle()
                            .strokeBorder(Theme.mint, lineWidth: 1.6 * unit)
                            .padding(-3.6 * unit)
                    }
                    .opacity(isSelected ? 1 : 0)
                }
                .overlay(alignment: .bottomTrailing) {
                    Circle()
                        .fill(agent.isLive ? Theme.mint : Theme.idle)
                        .frame(width: 7 * unit, height: 7 * unit)
                        .padding(2 * unit)
                        .background(Theme.background, in: Circle())
                        .offset(x: unit, y: unit)
                }
                .opacity(isSelected ? 1 : 0.82)
            Text(agent.name)
                .conceptFont(11, weight: isSelected ? .semibold : .medium, unit: unit, relativeTo: .caption2)
                .foregroundStyle(isSelected ? Theme.ink : Theme.mute)
                .lineLimit(1)
        }
        .frame(width: 54 * unit)
        .contentShape(Rectangle())
    }
}
