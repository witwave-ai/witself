import SwiftUI

/// The screen's title, with the "SAMPLE" tag where it shows sample data.
struct ScreenTitle: View {
    let title: String
    let identifier: String
    let unit: CGFloat
    /// Whether the screen shows built-in sample data.
    var isSample = true

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10 * unit) {
            Text(title)
                .conceptFont(34, weight: .bold, unit: unit, relativeTo: .largeTitle)
                .tracking(-0.68 * unit)
                .foregroundStyle(Theme.ink)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier(identifier)
            if isSample {
                SampleTag(unit: unit)
            }
        }
        .lineLimit(1)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}
