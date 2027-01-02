import SwiftUI

/// The app's version and the public pages about WitSelf. Each page opens in
/// the browser. None of them sells anything: an app may not lead to a
/// purchase outside the App Store.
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
            CardTitle(title: "About", detail: AppVersion.text, unit: unit)
                .padding(.horizontal, Theme.cardInset * unit)
                .padding(.top, Theme.cardTop * unit)
                .padding(.bottom, CardTitle.gap * unit)
            ForEach(Self.pages) { page in
                CardDivider()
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
                    .padding(.horizontal, Theme.cardInset * unit)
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
        .card(unit: unit)
        .clipShape(RoundedRectangle(cornerRadius: Theme.cardRadius * unit, style: .continuous))
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}
