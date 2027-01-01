import SwiftUI

/// The version on screen: the agent's own description of it, what changed,
/// and the tool that drew it.
struct AvatarVersionCard: View {
    let agent: SampleAgent
    let index: Int
    let today: CalendarDay
    let unit: CGFloat

    var body: some View {
        let version = agent.avatar[index]
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(
                title: "Version \(index + 1)",
                detail: "since \(today.adding(days: -version.daysAgo).monthAndDay(short: true))",
                unit: unit
            )
            // Every version of the agent takes the room of its longest
            // description, so that the card keeps its height in the film.
            ZStack(alignment: .topLeading) {
                ForEach(agent.avatar.indices, id: \.self) { other in
                    Text(agent.avatar[other].words)
                        .conceptFont(14, unit: unit)
                        .lineSpacing(2 * unit)
                        .foregroundStyle(Theme.softInk)
                        .fixedSize(horizontal: false, vertical: true)
                        .opacity(other == index ? 1 : 0)
                        .accessibilityHidden(other != index)
                }
            }
            .padding(.top, 8 * unit)
            HStack(spacing: 6 * unit) {
                ForEach(changes, id: \.self) { change in
                    Text(change)
                        .conceptFont(10.5, weight: .semibold, unit: unit, relativeTo: .caption2)
                        .foregroundStyle(Theme.violetInk)
                        .padding(.horizontal, 8 * unit)
                        .frame(minHeight: 18 * unit)
                        .background(Theme.violet.opacity(0.15), in: Capsule())
                }
                Spacer(minLength: 0)
                Text("by \(version.tool)")
                    .conceptFont(11.5, unit: unit, relativeTo: .caption)
                    .foregroundStyle(Theme.mute)
                    .accessibilityLabel("Drawn by \(version.tool)")
            }
            .lineLimit(1)
            .minimumScaleFactor(0.6)
            .padding(.top, 8 * unit)
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        }
        .padding(.horizontal, Theme.cardInset * unit)
        .padding(.top, Theme.cardTop * unit)
        .padding(.bottom, 12 * unit)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(unit: unit)
        .accessibilityElement(children: .combine)
        // Read as one, it is more than the heading it starts with.
        .accessibilityRemoveTraits(.isHeader)
        .accessibilityIdentifier("avatar.version")
    }

    private var changes: [String] {
        guard index > 0 else { return ["First portrait"] }
        return agent.avatar[index].changes(since: agent.avatar[index - 1]).map(\.changed)
    }
}

/// Every version side by side, and the button that plays them as a film.
struct AvatarEvolutionCard: View {
    let agent: SampleAgent
    let index: Int
    let isPlaying: Bool
    let today: CalendarDay
    let unit: CGFloat
    let choose: (Int) -> Void
    let play: () -> Void

    var body: some View {
        let count = agent.avatar.count
        VStack(spacing: 0) {
            CardTitle(
                title: "Evolution",
                detail: count == 1 ? "the first of many" : "\(count) versions so far",
                unit: unit
            )
            HStack(alignment: .top, spacing: 0) {
                ForEach(agent.avatar.indices, id: \.self) { other in
                    button(other)
                }
                Spacer(minLength: 0)
                    .layoutPriority(-1)
                playButton
            }
            .padding(.top, 9 * unit)
            // The pictures stand in columns wider than themselves.
            .padding(.leading, -4 * unit)
        }
        .padding(.horizontal, Theme.cardInset * unit)
        .padding(.top, Theme.cardTop * unit)
        .padding(.bottom, 11 * unit)
        .card(unit: unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("avatar.evolution")
    }

    private func button(_ other: Int) -> some View {
        let isSelected = other == index
        let day = today.adding(days: -agent.avatar[other].daysAgo)
        return Button {
            choose(other)
        } label: {
            VStack(spacing: 5 * unit) {
                AvatarPicture(version: agent.avatar[other])
                    .frame(width: 40 * unit, height: 40 * unit)
                    .opacity(isSelected ? 1 : 0.55)
                    .overlay {
                        Circle()
                            .strokeBorder(Theme.mint, lineWidth: 1.6 * unit)
                            .padding(-3.4 * unit)
                            .shadow(color: Theme.mint.opacity(0.6), radius: 5 * unit)
                            .opacity(isSelected ? 1 : 0)
                    }
                Text(day.monthAndDay(short: true))
                    .conceptFont(10, weight: .medium, unit: unit, relativeTo: .caption2)
                    .foregroundStyle(isSelected ? Theme.ink : Theme.mute)
                    .lineLimit(1)
                    .minimumScaleFactor(0.6)
                    .padding(.horizontal, 3 * unit)
                    // Side by side they have room for no more.
                    .dynamicTypeSize(...DynamicTypeSize.xLarge)
            }
            .padding(.top, 3.4 * unit)
            .frame(maxWidth: 51 * unit)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Version \(other + 1), \(day.monthAndDay(short: false))")
        .accessibilityAddTraits(isSelected ? .isSelected : [])
        .accessibilityIdentifier("avatar.version.\(other + 1)")
    }

    private var playButton: some View {
        Button(action: play) {
            Image(systemName: isPlaying ? "pause.fill" : "play.fill")
                .font(.system(size: 16 * unit, weight: .semibold))
                .foregroundStyle(Theme.background)
                .frame(width: 44 * unit, height: 44 * unit)
                .background(Theme.mint, in: Circle())
                .shadow(color: Theme.mint.opacity(0.35), radius: 11 * unit)
                .contentShape(Circle())
        }
        .buttonStyle(.plain)
        .padding(.top, 1.4 * unit)
        .accessibilityLabel(isPlaying ? "Pause" : "Play the film")
        .accessibilityIdentifier("avatar.play")
    }
}
