import SwiftUI

/// The screen's title with its "SAMPLE" tag.
struct UsageTitle: View {
    let unit: CGFloat

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10 * unit) {
            Text("Usage")
                .conceptFont(34, weight: .bold, unit: unit, relativeTo: .largeTitle)
                .tracking(-0.68 * unit)
                .foregroundStyle(Theme.ink)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("usage.title")
            SampleTag(unit: unit)
        }
        .lineLimit(1)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}

/// The pill that names the agent the screen is about and opens the list of
/// agents to choose another.
struct AgentMenu: View {
    let agents: [SampleAgent]
    @Binding var selection: SampleAgent.ID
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
                AgentPortrait(portrait: agent.portrait)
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
        .accessibilityIdentifier("usage.agentMenu")
    }
}

/// The three periods side by side; the selected one is raised.
struct PeriodControl: View {
    @Binding var selection: UsagePeriod
    let unit: CGFloat
    /// Whether the raised part slides to the period that is chosen.
    let animates: Bool

    @Namespace private var raised

    var body: some View {
        HStack(spacing: 0) {
            ForEach(UsagePeriod.allCases) { period in
                let isSelected = period == selection
                Button {
                    withAnimation(animates ? .snappy(duration: 0.28) : nil) {
                        selection = period
                    }
                } label: {
                    Text(period.title)
                        .conceptFont(13.5, weight: .semibold, unit: unit, relativeTo: .footnote)
                        .foregroundStyle(isSelected ? Theme.ink : Theme.mute)
                        .lineLimit(1)
                        .minimumScaleFactor(0.7)
                        .frame(maxWidth: .infinity, minHeight: 30 * unit)
                        .background {
                            if isSelected {
                                RoundedRectangle(cornerRadius: 9.5 * unit, style: .continuous)
                                    .fill(.white.opacity(0.17))
                                    .shadow(color: .black.opacity(0.3), radius: 3 * unit, y: unit)
                                    .matchedGeometryEffect(id: "raised", in: raised)
                            }
                        }
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityAddTraits(isSelected ? .isSelected : [])
                .accessibilityIdentifier("usage.period.\(period.barCount)")
            }
        }
        .padding(3 * unit)
        .background(.white.opacity(0.07), in: RoundedRectangle(cornerRadius: 12 * unit, style: .continuous))
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Period")
    }
}

extension View {
    /// The small spaced capitals that head a card or a section.
    func cardLabel(unit: CGFloat, color: Color = Theme.mute) -> some View {
        conceptFont(10.5, weight: .semibold, design: .monospaced, unit: unit, relativeTo: .caption2)
            .tracking(1.47 * unit)
            .foregroundStyle(color)
    }
}
