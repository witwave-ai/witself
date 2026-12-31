import SwiftUI

/// Which AI tools the agent's recorded entries came from, as shares of one
/// bar.
struct ToolShareCard: View {
    /// The shares in percent, the largest first.
    let shares: [SampleAgent.ToolShare]
    let unit: CGFloat

    private static let colors = [Theme.mint, Color(hex: 0x4FB79B), Color(hex: 0x2C6F5F)]

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
                Text("BY TOOL")
                    .cardLabel(unit: unit)
                Spacer(minLength: 0)
                Text("share of recorded entries")
                    .conceptFont(11.5, unit: unit, relativeTo: .caption)
                    .foregroundStyle(Theme.faint)
            }
            .lineLimit(1)
            .minimumScaleFactor(0.7)
            bar
                .padding(.top, 8 * unit)
            legend
                .padding(.top, 9 * unit)
        }
        .padding(.horizontal, 18 * unit)
        .padding(.vertical, 13 * unit)
        .glassCard(cornerRadius: 22 * unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("By tool, share of recorded entries")
        .accessibilityValue(shares.map { "\($0.tool) \($0.percent) percent" }.joined(separator: ", "))
        .accessibilityIdentifier("usage.tools")
    }

    private func color(_ index: Int) -> Color {
        Self.colors[min(index, Self.colors.count - 1)]
    }

    private var bar: some View {
        GeometryReader { room in
            let gap = 2 * unit
            let width = max(room.size.width - CGFloat(shares.count - 1) * gap, 0)
            HStack(spacing: gap) {
                ForEach(Array(shares.enumerated()), id: \.offset) { index, share in
                    color(index)
                        .frame(width: width * CGFloat(share.percent) / 100)
                }
            }
        }
        .frame(height: 8 * unit)
        .clipShape(RoundedRectangle(cornerRadius: 4 * unit, style: .continuous))
    }

    /// The tools side by side, spread over the width; one under the other
    /// where the text is too large for that.
    private var legend: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: 0) {
                ForEach(Array(shares.enumerated()), id: \.offset) { index, share in
                    if index > 0 {
                        Spacer(minLength: 8 * unit)
                    }
                    entry(index, share)
                }
                if shares.count == 1 {
                    Spacer(minLength: 0)
                }
            }
            VStack(alignment: .leading, spacing: 3 * unit) {
                ForEach(Array(shares.enumerated()), id: \.offset) { index, share in
                    entry(index, share)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func entry(_ index: Int, _ share: SampleAgent.ToolShare) -> some View {
        HStack(spacing: 5 * unit) {
            Circle()
                .fill(color(index))
                .frame(width: 6.5 * unit, height: 6.5 * unit)
            Text("\(share.tool) \(share.percent)%")
                .conceptFont(11.5, unit: unit, relativeTo: .caption)
                .foregroundStyle(Theme.label)
                .lineLimit(1)
        }
    }
}
