import SwiftUI

/// The screen's title with its "SAMPLE" tag.
struct ScreenTitle: View {
    let title: String
    let identifier: String
    let unit: CGFloat

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10 * unit) {
            Text(title)
                .conceptFont(34, weight: .bold, unit: unit, relativeTo: .largeTitle)
                .tracking(-0.68 * unit)
                .foregroundStyle(Theme.ink)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier(identifier)
            SampleTag(unit: unit)
        }
        .lineLimit(1)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}
