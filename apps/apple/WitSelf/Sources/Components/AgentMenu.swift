import SwiftUI

/// The pill that names the agent the screen is about and opens the list of
/// agents to choose another.
struct AgentMenu: View {
    let agents: [SampleAgent]
    @Binding var selection: SampleAgent.ID
    let identifier: String
    let unit: CGFloat

    var body: some View {
        let agent = agents.first { $0.id == selection } ?? agents[0]
        Menu {
            Picker("Agent", selection: $selection) {
                ForEach(agents) { agent in
                    Text(agent.name)
                        .tag(agent.id)
                }
            }
        } label: {
            HStack(spacing: 7 * unit) {
                AgentPortrait(agent: agent)
                    .frame(width: 22 * unit, height: 22 * unit)
                Text(agent.name)
                    .conceptFont(14, weight: .semibold, unit: unit, relativeTo: .subheadline)
                    .foregroundStyle(Theme.ink)
                Image(systemName: "chevron.down")
                    .font(.system(size: 9 * unit, weight: .bold))
                    .foregroundStyle(Theme.mute)
                    .accessibilityHidden(true)
            }
            .lineLimit(1)
            .padding(.leading, 5 * unit)
            .padding(.trailing, 12 * unit)
            .frame(minHeight: 32 * unit)
            .background(.white.opacity(0.08), in: Capsule())
            .overlay {
                Capsule().strokeBorder(.white.opacity(0.09), lineWidth: 1)
            }
            .contentShape(Capsule())
        }
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityLabel("Agent")
        .accessibilityValue(agent.name)
        .accessibilityIdentifier(identifier)
    }
}
