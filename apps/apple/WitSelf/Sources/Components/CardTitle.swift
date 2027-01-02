import SwiftUI

/// The title row at the top of a card: the title on the left and, where
/// there is one, a short detail on the right. Every card with a title wears
/// this row, inside the card.
struct CardTitle: View {
    /// The title as it is spoken; it is shown in capitals.
    let title: String
    var detail: String?
    /// What VoiceOver says for the detail, where it is not what is shown.
    var spokenDetail: String?
    let unit: CGFloat

    /// The room between the title row and what follows it in the card.
    static let gap: CGFloat = 10

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
            Text(title.uppercased())
                .cardTitleStyle(unit: unit)
                .accessibilityLabel(title)
                .accessibilityAddTraits(.isHeader)
            Spacer(minLength: 0)
            if let detail {
                Text(detail)
                    .cardDetailStyle(unit: unit)
                    .accessibilityLabel(spokenDetail ?? detail)
            }
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
    }
}

extension View {
    /// The type of a card's title: small spaced capitals.
    func cardTitleStyle(unit: CGFloat) -> some View {
        conceptFont(10.5, weight: .semibold, design: .monospaced, unit: unit, relativeTo: .caption2)
            .tracking(1.47 * unit)
            .foregroundStyle(Theme.accent)
    }

    /// The type of the detail at the end of a card's title row.
    func cardDetailStyle(unit: CGFloat) -> some View {
        conceptFont(12, unit: unit, relativeTo: .caption)
            .foregroundStyle(Theme.mute)
    }

    /// The surface every card shares: one radius and one glass.
    func card(unit: CGFloat) -> some View {
        glassCard(cornerRadius: Theme.cardRadius * unit)
    }
}
