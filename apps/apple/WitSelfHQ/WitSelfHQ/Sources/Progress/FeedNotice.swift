import SwiftUI

/// Says why the newest numbers are not here and which ones are, and offers to
/// ask again. It stands above the numbers and covers none of them.
struct FeedNotice: View {
    let trouble: FeedTrouble
    /// When the numbers on screen were made.
    let madeAt: Date
    let now: Date
    let isChecking: Bool
    let unit: CGFloat
    let retry: () async -> Void

    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        // At the largest sizes the button goes under the words.
        let row = typeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 4 * unit))
            : AnyLayout(HStackLayout(spacing: 12 * unit))
        row {
            HStack(spacing: 12 * unit) {
                Image(systemName: trouble.symbol)
                    .conceptFont(17, weight: .semibold, unit: unit, relativeTo: .body)
                    .foregroundStyle(Theme.orange)
                    .frame(minWidth: 24 * unit)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 1 * unit) {
                    Text(trouble.title(now: now))
                        .conceptFont(14.5, weight: .semibold, unit: unit, relativeTo: .subheadline)
                        .foregroundStyle(Theme.ink)
                    Text("You see the numbers from \(Moment.words(madeAt, now: now)).")
                        .conceptFont(12, unit: unit, relativeTo: .caption)
                        .foregroundStyle(Theme.label)
                }
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("progress.notice")
            Button {
                Task { await retry() }
            } label: {
                Text("Try again")
                    .conceptFont(13, weight: .semibold, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(Theme.accent)
                    .padding(.horizontal, 13 * unit)
                    .frame(minHeight: 32 * unit)
                    .background(Theme.accent.opacity(0.14), in: Capsule())
                    .frame(minHeight: 44)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .fixedSize()
            .disabled(isChecking)
            .opacity(isChecking ? 0.45 : 1)
            .accessibilityIdentifier("progress.retry")
        }
        .padding(.leading, 13 * unit)
        .padding(.trailing, 9 * unit)
        .padding(.vertical, 6 * unit)
        .frame(maxWidth: .infinity, alignment: .leading)
        .glassCard(cornerRadius: 18 * unit)
        .accessibilityElement(children: .contain)
    }
}
