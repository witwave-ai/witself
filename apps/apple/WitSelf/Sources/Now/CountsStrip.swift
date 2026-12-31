import SwiftUI

/// The seven counts of the last 24 hours, side by side and never added
/// together.
struct CountsStrip: View {
    /// The count for each kind, in `ActivityKind` order.
    let counts: [Int]
    let unit: CGFloat
    /// Whether a count rolls to its new value.
    let rolls: Bool

    var body: some View {
        HStack(spacing: 0) {
            ForEach(ActivityKind.allCases) { kind in
                let count = counts[kind.rawValue]
                VStack(spacing: 1.5 * unit) {
                    Text(count, format: .number)
                        .conceptFont(16.5, weight: .semibold, unit: unit, relativeTo: .callout)
                        .monospacedDigit()
                        .foregroundStyle(Theme.ink)
                        .contentTransition(rolls ? .numericText(value: Double(count)) : .identity)
                        .animation(rolls ? .snappy(duration: 0.45) : nil, value: count)
                    Text(kind.code)
                        .conceptFont(9.5, weight: .bold, design: .monospaced, unit: unit, relativeTo: .caption2)
                        .tracking(0.76 * unit)
                        .foregroundStyle(kind.color)
                }
                .lineLimit(1)
                .minimumScaleFactor(0.7)
                .frame(maxWidth: .infinity)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(kind.title)
                .accessibilityValue("\(count) in the last 24 hours")
            }
        }
        .padding(.top, 9 * unit)
        .padding(.bottom, 13.5 * unit)
        .frame(maxWidth: .infinity)
        .glassCard(cornerRadius: 20 * unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}
