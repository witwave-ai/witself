import SwiftUI

/// The parts of the product the work went into lately, the busiest first.
struct PartsCard: View {
    let parts: [ProgressReport.Part]
    /// The name of the days it covers.
    let days: String
    let unit: CGFloat

    /// The width of the names' column. It grows with the text size.
    @ScaledMetric(relativeTo: .subheadline) private var names: CGFloat = 146

    var body: some View {
        let most = max(parts.map(\.changes).max() ?? 0, 1)
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(title: "Where the work goes", detail: days, unit: unit)
                // A long title beside a long detail: both stay whole.
                .dynamicTypeSize(...DynamicTypeSize.xLarge)
                .padding(.bottom, 5 * unit)
            ForEach(parts, id: \.name) { part in
                row(part, most: most)
            }
            Text("Changes that touched each part. One change can touch several.")
                .conceptFont(12, unit: unit, relativeTo: .caption)
                .foregroundStyle(Theme.mute)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 6 * unit)
        }
        .progressCard(unit: unit)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("progress.parts")
    }

    private func row(_ part: ProgressReport.Part, most: Int) -> some View {
        HStack(spacing: 0) {
            Text(part.name)
                .conceptFont(14, unit: unit, relativeTo: .subheadline)
                .foregroundStyle(Theme.softInk)
                .frame(width: min(names, 176) * unit, alignment: .leading)
            GeometryReader { room in
                UnevenRoundedRectangle(
                    bottomTrailingRadius: 4 * unit,
                    topTrailingRadius: 4 * unit,
                    style: .continuous
                )
                .fill(Theme.ramp[3])
                .frame(width: max(room.size.width * CGFloat(part.changes) / CGFloat(most), 3 * unit))
            }
            .frame(height: 12 * unit)
            Text(part.changes, format: .number)
                .conceptFont(14, weight: .semibold, unit: unit, relativeTo: .subheadline)
                .monospacedDigit()
                .foregroundStyle(Theme.ink)
                .frame(width: 38 * unit, alignment: .trailing)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .frame(minHeight: 31 * unit)
        .contentShape(.accessibility, Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(part.name)
        .accessibilityValue(part.changes == 1 ? "1 change" : "\(part.changes) changes")
        .accessibilityIdentifier("progress.part")
    }
}
