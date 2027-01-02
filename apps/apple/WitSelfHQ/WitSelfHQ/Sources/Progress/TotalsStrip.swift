import SwiftUI

/// Three numbers side by side: every change, every release, and the changes
/// of the last 30 days.
struct TotalsStrip: View {
    let report: ProgressReport
    /// The changes of the last 30 days, and whether those days end today.
    let lately: Int
    let isCurrent: Bool
    /// The name of those days in full, for VoiceOver.
    let latelyName: String
    let unit: CGFloat

    var body: some View {
        HStack(spacing: 8 * unit) {
            total(report.changes, "changes", identifier: "progress.changes")
            total(report.releases, "releases", identifier: "progress.releases")
            total(lately, isCurrent ? latelyName : "in 30 days", spoken: "changes, \(latelyName)", identifier: "progress.lately")
        }
        // Tiles of one height, also where one name has to shrink.
        .fixedSize(horizontal: false, vertical: true)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    private func total(_ number: Int, _ name: String, spoken: String? = nil, identifier: String) -> some View {
        VStack(alignment: .leading, spacing: 1 * unit) {
            Text(number, format: .number)
                .conceptFont(22, weight: .bold, unit: unit, relativeTo: .title2)
                .foregroundStyle(Theme.ink)
                .contentTransition(.numericText(value: Double(number)))
            Text(name)
                .conceptFont(12, unit: unit, relativeTo: .caption)
                .foregroundStyle(Theme.label)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .padding(.horizontal, 13 * unit)
        .padding(.vertical, 10 * unit)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
        .glassCard(cornerRadius: 18 * unit)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken ?? name)
        .accessibilityValue(number.formatted())
        .accessibilityIdentifier(identifier)
    }
}
