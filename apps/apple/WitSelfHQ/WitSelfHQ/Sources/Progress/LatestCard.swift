import SwiftUI

/// The latest finished changes and releases, newest first: each with its part
/// and its time under it or, where there is the width, at the end of its row.
struct LatestCard: View {
    let entries: [ProgressReport.Entry]
    let now: Date
    let isWide: Bool
    let unit: CGFloat

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(title: "Latest", detail: "newest first", unit: unit)
                .padding(.bottom, 4 * unit)
            ForEach(Array(entries.enumerated()), id: \.offset) { place, entry in
                row(entry)
                    // A hairline over every row but the first.
                    .overlay(alignment: .top) {
                        Rectangle()
                            .fill(.white.opacity(place == 0 ? 0 : 0.06))
                            .frame(height: 1)
                    }
            }
        }
        .progressCard(unit: unit)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("progress.latest")
    }

    private func row(_ entry: ProgressReport.Entry) -> some View {
        HStack(spacing: 11 * unit) {
            if entry.kind == .release {
                ReleaseMark(unit: unit)
            } else {
                LiveDot(size: 8 * unit, glows: false)
                    .frame(width: 9 * unit)
            }
            if isWide {
                title(entry)
                Spacer(minLength: 12 * unit)
                Text(caption(entry))
                    .captionStyle(unit: unit)
                    .fixedSize()
            } else {
                VStack(alignment: .leading, spacing: 1 * unit) {
                    title(entry)
                    Text(caption(entry))
                        .captionStyle(unit: unit)
                        .minimumScaleFactor(0.7)
                }
                Spacer(minLength: 0)
            }
        }
        .padding(.vertical, 8 * unit)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(entry.title)
        .accessibilityValue(caption(entry))
        .accessibilityIdentifier("progress.entry")
    }

    private func title(_ entry: ProgressReport.Entry) -> some View {
        Text(entry.title)
            .conceptFont(14.5, unit: unit, relativeTo: .subheadline)
            .foregroundStyle(Theme.ink)
            .lineLimit(2)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func caption(_ entry: ProgressReport.Entry) -> String {
        let moment = Moment.words(entry.at, now: now)
        return entry.part.map { "\($0) · \(moment)" } ?? moment
    }
}

private extension View {
    func captionStyle(unit: CGFloat) -> some View {
        conceptFont(12, unit: unit, relativeTo: .caption)
            .foregroundStyle(Theme.mute)
            .lineLimit(1)
    }
}
