import SwiftUI

/// What the days and the weeks share: one column for each week, so that the
/// two charts line up.
struct WeekColumns: Equatable {
    let count: Int
    let width: CGFloat
    let unit: CGFloat

    /// From one week to the next.
    var pitch: CGFloat { width / CGFloat(max(count, 1)) }
    /// The width of a mark; the rest of the pitch is the gap.
    var mark: CGFloat { max(pitch - 2 * unit, 1) }

    func start(_ week: Int) -> CGFloat {
        CGFloat(week) * pitch + (pitch - mark) / 2
    }

    /// The week at `x`, kept within the chart.
    func week(at x: CGFloat) -> Int {
        min(max(Int(x / pitch), 0), count - 1)
    }
}

/// The names of the months under a chart, each from the week it begins in.
struct MonthMarks: View {
    let history: WorkHistory
    let columns: WeekColumns

    var body: some View {
        ZStack(alignment: .topLeading) {
            Color.clear
            ForEach(history.months, id: \.week) { month in
                let start = columns.start(month.week)
                // A month that begins at the very end has no room for its
                // name.
                if start + 24 * columns.unit <= columns.width {
                    Text(month.name)
                        .chartMark(unit: columns.unit)
                        .offset(x: start)
                }
            }
        }
        .frame(width: columns.width, height: 15 * columns.unit)
        .accessibilityHidden(true)
    }
}

/// The small diamond that stands for a release.
struct ReleaseMark: View {
    let unit: CGFloat

    var body: some View {
        RoundedRectangle(cornerRadius: 1 * unit, style: .continuous)
            .fill(Theme.sky)
            .frame(width: 6 * unit, height: 6 * unit)
            .rotationEffect(.degrees(45))
            .frame(width: 9 * unit, height: 9 * unit)
            .accessibilityHidden(true)
    }
}

/// The large number a card leads with and the words that go on from it.
struct LeadFigure: View {
    let number: Int
    let words: String
    let unit: CGFloat
    /// Whether the number rolls to a new value.
    var rolls = false

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8 * unit) {
            Text(number, format: .number)
                .conceptFont(36, weight: .bold, unit: unit, relativeTo: .largeTitle)
                .tracking(-0.7 * unit)
                .foregroundStyle(Theme.ink)
                .contentTransition(rolls ? .numericText(value: Double(number)) : .identity)
                .layoutPriority(1)
            Text(words)
                .conceptFont(14, weight: .medium, unit: unit, relativeTo: .subheadline)
                .foregroundStyle(Theme.label)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.6)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

extension View {
    /// The type of the small words in and under a chart.
    func chartMark(unit: CGFloat) -> some View {
        conceptFont(11.5, unit: unit, relativeTo: .caption2)
            .foregroundStyle(Theme.mute)
            .lineLimit(1)
            .fixedSize()
    }

    /// A card's title row above its content, with the insets every card has.
    func progressCard(unit: CGFloat) -> some View {
        padding(.horizontal, Theme.cardInset * unit)
            .padding(.top, Theme.cardTop * unit)
            .padding(.bottom, 13 * unit)
            .card(unit: unit)
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}
