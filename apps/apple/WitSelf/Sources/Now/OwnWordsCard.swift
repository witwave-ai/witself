import SwiftUI

/// "In <agent>'s own words": the notes the agent wrote in the last 24 hours
/// when it reached a milestone, a decision or a lesson. No model runs for
/// this.
struct OwnWordsCard: View {
    let agent: SampleAgent
    /// The notes written in the last 24 hours.
    let notes: [SampleAgent.Note]
    let unit: CGFloat

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            // The hours the card covers stand at the end of the title row
            // where there is room for them; VoiceOver hears them in the title.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 6 * unit) {
                    title
                    Spacer(minLength: 6 * unit)
                    window
                }
                title
            }
            if notes.isEmpty {
                Text("Nothing in the last 24 hours. A line appears here when \(agent.name) notes a milestone, a decision or a lesson.")
                    .conceptFont(14.5, unit: unit)
                    .lineSpacing(2.2 * unit)
                    .foregroundStyle(Theme.mute)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 7.6 * unit)
                    .padding(.bottom, 8.6 * unit)
            } else {
                Text(notes.map(\.text).joined(separator: " "))
                    .conceptFont(14.5, unit: unit)
                    .lineSpacing(2.2 * unit)
                    .foregroundStyle(Theme.softInk)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 7.6 * unit)
                footer
                    .padding(.top, 6.6 * unit)
                    .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            }
        }
        .padding(.horizontal, 16 * unit)
        .padding(.top, 14 * unit)
        .padding(.bottom, 7 * unit)
        .frame(maxWidth: .infinity, alignment: .leading)
        .glassCard(cornerRadius: 26 * unit)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("now.ownWords")
    }

    private var title: some View {
        HStack(spacing: 6 * unit) {
            Sparkle()
                .fill(Theme.violet)
                .frame(width: 12 * unit, height: 12 * unit)
                .accessibilityHidden(true)
            Text("IN \(agent.name.uppercased())'S OWN WORDS")
                .conceptFont(10.5, weight: .bold, design: .monospaced, unit: unit, relativeTo: .caption2)
                .tracking(1.47 * unit)
                .foregroundStyle(Theme.mute)
                .lineLimit(1)
                .minimumScaleFactor(0.6)
                .accessibilityLabel("The last 24 hours, in \(agent.name)'s own words")
                .accessibilityAddTraits(.isHeader)
        }
    }

    private var window: some View {
        Text("LAST 24 HOURS")
            .conceptFont(9.5, design: .monospaced, unit: unit, relativeTo: .caption2)
            .tracking(0.76 * unit)
            .foregroundStyle(Theme.mute)
            .lineLimit(1)
            .fixedSize()
            .accessibilityHidden(true)
    }

    /// What the notes are, and how many memories they come from: on one row
    /// as drawn, or stacked when larger text makes the row too narrow.
    private var footer: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: 6 * unit) {
                chips
                Spacer(minLength: 8 * unit)
                memoriesCount
            }
            VStack(alignment: .leading, spacing: 6 * unit) {
                HStack(spacing: 6 * unit) { chips }
                memoriesCount
            }
            VStack(alignment: .leading, spacing: 6 * unit) {
                chips
                memoriesCount
            }
        }
    }

    private var chips: some View {
        ForEach(tallies, id: \.self) { tally in
            Text(tally)
                .conceptFont(10.5, weight: .semibold, unit: unit, relativeTo: .caption2)
                .foregroundStyle(Theme.violetInk)
                .lineLimit(1)
                .padding(.horizontal, 8 * unit)
                .frame(minHeight: 18 * unit)
                .background(Theme.violet.opacity(0.15), in: Capsule())
        }
    }

    /// How many memories the notes come from. Plain text: nothing opens
    /// from here.
    private var memoriesCount: some View {
        let count = notes.count == 1 ? "1 memory" : "\(notes.count) memories"
        return Text(count)
            .conceptFont(11.5, unit: unit, relativeTo: .caption)
            .foregroundStyle(Theme.mute)
            .lineLimit(1)
            .accessibilityLabel(count)
    }

    /// "1 milestone", "2 decisions", "1 lesson": one per kind present.
    private var tallies: [String] {
        SampleAgent.Note.Kind.allCases.compactMap { kind in
            let count = notes.count { $0.kind == kind }
            return count > 0 ? kind.label(count) : nil
        }
    }
}

/// The four-pointed spark beside the card's label.
private struct Sparkle: Shape {
    func path(in rect: CGRect) -> Path {
        // The concept's 12-point outline, scaled to the frame.
        let k = min(rect.width, rect.height) / 12
        func point(_ x: CGFloat, _ y: CGFloat) -> CGPoint {
            CGPoint(x: rect.minX + x * k, y: rect.minY + y * k)
        }
        var path = Path()
        path.move(to: point(6, 0))
        path.addCurve(to: point(12, 6), control1: point(6.5, 3.2), control2: point(8.8, 5.5))
        path.addCurve(to: point(6, 12), control1: point(8.8, 6.5), control2: point(6.5, 8.8))
        path.addCurve(to: point(0, 6), control1: point(5.5, 8.8), control2: point(3.2, 6.5))
        path.addCurve(to: point(6, 0), control1: point(3.2, 5.5), control2: point(5.5, 3.2))
        path.closeSubpath()
        return path
    }
}
