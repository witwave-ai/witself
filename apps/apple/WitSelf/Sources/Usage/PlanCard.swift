import SwiftUI

/// The account's plan and how much of it is used: the agents on the account,
/// and what the agent on screen has stored against the plan's limits for one
/// agent.
struct PlanCard: View {
    let plan: SamplePlan
    let agent: SampleAgent
    /// How many agents the account has.
    let agentCount: Int
    let today: CalendarDay
    let unit: CGFloat

    var body: some View {
        VStack(spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
                Text("\(plan.name.uppercased()) PLAN")
                    .cardLabel(unit: unit, color: Theme.mint)
                    .accessibilityLabel("\(plan.name) plan")
                    .accessibilityAddTraits(.isHeader)
                Spacer(minLength: 0)
                Text("renews \(plan.renewal(after: today, short: true))")
                    .conceptFont(12.5, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(Theme.mute)
                    .accessibilityLabel("Renews \(plan.renewal(after: today, short: false))")
            }
            .lineLimit(1)
            .minimumScaleFactor(0.7)
            VStack(spacing: 4 * unit) {
                meter("Agents", spoken: "Agents", used: agentCount, limit: plan.agentLimit)
                meter(
                    "Memories", spoken: "\(agent.name)'s memories",
                    used: agent.inventory.memories, limit: plan.memoryLimit
                )
                meter("Facts", spoken: "\(agent.name)'s facts", used: agent.inventory.facts, limit: plan.factLimit)
                meter(
                    "Secrets", spoken: "\(agent.name)'s secrets",
                    used: agent.inventory.secrets, limit: plan.secretLimit
                )
            }
            .padding(.top, 9 * unit)
        }
        .padding(.horizontal, 18 * unit)
        .padding(.top, 15 * unit)
        .padding(.bottom, 10 * unit)
        .glassCard(cornerRadius: 26 * unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    /// One line: what is counted, how much of the limit is used, and the
    /// same as a bar.
    private func meter(_ title: String, spoken: String, used: Int, limit: Int) -> some View {
        let share = limit > 0 ? min(max(Double(used) / Double(limit), 0), 1) : 0
        return VStack(spacing: 3.5 * unit) {
            HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
                Text(title)
                    .conceptFont(13.5, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(Theme.label)
                Spacer(minLength: 0)
                Text("\(used.formatted()) of \(limit.formatted())")
                    .conceptFont(13.5, weight: .semibold, unit: unit, relativeTo: .footnote)
                    .monospacedDigit()
                    .foregroundStyle(Theme.ink)
            }
            .lineLimit(1)
            .minimumScaleFactor(0.7)
            Capsule()
                .fill(.white.opacity(0.08))
                .frame(height: 4 * unit)
                .overlay(alignment: .leading) {
                    GeometryReader { track in
                        Capsule()
                            .fill(
                                LinearGradient(
                                    colors: [Color(hex: 0x3FD3A8), Theme.mint],
                                    startPoint: .leading,
                                    endPoint: .trailing
                                )
                            )
                            // The shortest bar still shows as a bar.
                            .frame(width: track.size.width * max(share, 0.022))
                            .shadow(color: Theme.mint.opacity(0.5), radius: 4 * unit)
                    }
                }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken)
        .accessibilityValue("\(used.formatted()) of \(limit.formatted())")
    }
}
