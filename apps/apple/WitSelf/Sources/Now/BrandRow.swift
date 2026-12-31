import SwiftUI

/// The top row: the mark, the wordmark with its "SAMPLE" tag, and how many
/// agents are live.
struct BrandRow: View {
    let liveCount: Int
    let unit: CGFloat
    let pulses: Bool

    var body: some View {
        HStack(spacing: 0) {
            Image("BrandMark")
                .resizable()
                .frame(width: 28 * unit, height: 28 * unit)
                .accessibilityHidden(true)
            Text("WitSelf")
                .conceptFont(17.5, weight: .bold, unit: unit, relativeTo: .headline)
                .tracking(-0.175 * unit)
                .foregroundStyle(Theme.ink)
                .accessibilityAddTraits(.isHeader)
                .padding(.leading, 9 * unit)
            Text("SAMPLE")
                .conceptFont(8.5, weight: .semibold, design: .monospaced, unit: unit, relativeTo: .caption2)
                .tracking(0.9 * unit)
                .foregroundStyle(Theme.mute)
                .padding(.horizontal, 5 * unit)
                .padding(.vertical, 2.5 * unit)
                .overlay {
                    RoundedRectangle(cornerRadius: 5 * unit, style: .continuous)
                        .strokeBorder(.white.opacity(0.16), lineWidth: 1)
                }
                .accessibilityLabel("Sample data")
                .padding(.leading, 8 * unit)
            Spacer(minLength: 8 * unit)
            livePill
        }
        .lineLimit(1)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    private var livePill: some View {
        HStack(spacing: 7 * unit) {
            LiveDot(size: 7 * unit, pulses: pulses)
            Text("\(liveCount) live")
                .conceptFont(12, design: .monospaced, unit: unit, relativeTo: .caption)
                .foregroundStyle(Theme.mint)
        }
        .padding(.horizontal, 11 * unit)
        .padding(.vertical, 4 * unit)
        .frame(minHeight: 26 * unit)
        .background(Theme.mint.opacity(0.10), in: Capsule())
        .overlay {
            Capsule().strokeBorder(Theme.mint.opacity(0.28), lineWidth: 1)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(liveCount == 1 ? "1 agent live" : "\(liveCount) agents live")
    }
}
