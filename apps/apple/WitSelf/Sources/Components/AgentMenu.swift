import SwiftUI

/// The pill that names the agent the screen is about and opens the list of
/// agents to choose another.
struct AgentMenu: View {
    let agents: [SampleAgent]
    @Binding var selection: SampleAgent.ID
    let identifier: String
    let unit: CGFloat

    var body: some View {
        PillMenu(
            title: "Agent",
            choices: agents.map(\.id),
            selection: $selection,
            identifier: identifier,
            unit: unit,
            name: { agent($0).name },
            mark: { AgentPortrait(agent: agent(selection)) }
        )
    }

    private func agent(_ id: SampleAgent.ID) -> SampleAgent {
        agents.first { $0.id == id } ?? agents[0]
    }
}
