import SwiftUI

/// The public pages about WitSelf. Each opens in the browser. None of them
/// sells anything: an app may not lead to a purchase outside the App Store.
struct AboutCard: View {
    let unit: CGFloat

    private struct Page: Identifiable {
        let id: String
        let title: String
        let address: URL
    }

    private static let pages = [
        Page(id: "privacy", title: "Privacy policy", address: URL(string: "https://self.witwave.ai/legal/privacy")!),
        Page(id: "terms", title: "Terms of service", address: URL(string: "https://self.witwave.ai/legal/terms")!),
        Page(
            id: "documentation",
            title: "Documentation",
            address: URL(string: "https://github.com/witwave-ai/witself/tree/main/docs")!
        ),
    ]

    var body: some View {
        VStack(spacing: 0) {
            ForEach(Self.pages) { page in
                if page.id != Self.pages.first?.id {
                    CardDivider()
                }
                Link(destination: page.address) {
                    HStack(spacing: 11 * unit) {
                        Text(page.title)
                            .conceptFont(15, unit: unit, relativeTo: .subheadline)
                            .foregroundStyle(Theme.ink)
                        Spacer(minLength: 0)
                        RowMark(symbol: "arrow.up.right", unit: unit)
                    }
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
                    .padding(.horizontal, 16 * unit)
                    .padding(.vertical, 7 * unit)
                    .frame(minHeight: max(44 * unit, 44))
                }
                .buttonStyle(CardRowStyle())
                .accessibilityLabel(page.title)
                .accessibilityValue(page.address.absoluteString)
                .accessibilityHint("Opens in the browser")
                .accessibilityIdentifier("account.page.\(page.id)")
            }
        }
        .glassCard(cornerRadius: 22 * unit)
        .clipShape(RoundedRectangle(cornerRadius: 22 * unit, style: .continuous))
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}
