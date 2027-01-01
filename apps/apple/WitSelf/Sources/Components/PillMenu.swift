import SwiftUI

/// The pill at the end of a screen's title row: it names what the screen is
/// about and opens the list to choose another.
struct PillMenu<Choice: Hashable, Mark: View>: View {
    /// What is chosen here, for VoiceOver.
    let title: String
    let choices: [Choice]
    @Binding var selection: Choice
    let identifier: String
    let unit: CGFloat
    let name: (Choice) -> String
    /// The small round picture in front of the name.
    @ViewBuilder let mark: () -> Mark

    var body: some View {
        Menu {
            Picker(title, selection: $selection) {
                ForEach(choices, id: \.self) { choice in
                    Text(name(choice))
                        .tag(choice)
                }
            }
        } label: {
            HStack(spacing: 7 * unit) {
                mark()
                    .frame(width: 22 * unit, height: 22 * unit)
                Text(name(selection))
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
        .accessibilityLabel(title)
        .accessibilityValue(name(selection))
        .accessibilityIdentifier(identifier)
    }
}
