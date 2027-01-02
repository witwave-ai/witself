import SwiftUI

/// Activity by kind over a period: a row for each kind with a bar for each
/// hour or day and the kind's total. Each row is on its own scale, and the
/// totals are never added together.
struct ActivityCard: View {
    let usage: SampleUsage
    let period: UsagePeriod
    /// The hour of the day the last bar of the 24 hours stands for.
    let currentHour: Int
    /// The day the last bar of the longer periods stands for.
    let today: CalendarDay
    let unit: CGFloat
    /// The width of a row's bars.
    let barsWidth: CGFloat
    /// Whether a total rolls to its new value.
    let rolls: Bool

    private static let weekdays = ["S", "M", "T", "W", "T", "F", "S"]
    /// The room above and under a row's content at its full height.
    private static let rowMargin: CGFloat = 7
    /// The least of that room, where the screen is short.
    private static let rowMarginFloor: CGFloat = 3.5

    /// The room two marks of two digits need between their middles, at unit
    /// 1. It grows with the text size, as the marks do.
    @ScaledMetric(relativeTo: .caption2) private var markRoom: CGFloat = 15.4

    var body: some View {
        VStack(spacing: 0) {
            CardTitle(title: "Activity", detail: "each kind on its own scale", unit: unit)
                .padding(.horizontal, Theme.cardInset * unit)
                .padding(.top, Theme.cardTop * unit)
                .fixedSize(horizontal: false, vertical: true)
            line {
                Color.clear
            } bars: {
                BarMarks(marks: marks, count: period.barCount, unit: unit)
            } total: {
                Color.clear
            }
            .frame(height: 13 * unit)
            .padding(.top, CardTitle.gap * unit)
            .padding(.bottom, 6 * unit)
            ForEach(ActivityKind.allCases) { kind in
                row(kind)
            }
        }
        .padding(.bottom, 8 * unit)
        .card(unit: unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }

    private func row(_ kind: ActivityKind) -> some View {
        let values = usage.bars[kind.rawValue]
        let total = values.reduce(0, +)
        return line {
            HStack(spacing: 10 * unit) {
                LiveDot(color: kind.color, size: 8 * unit)
                Text(kind.title)
                    .conceptFont(15, weight: .medium, unit: unit, relativeTo: .callout)
                    .foregroundStyle(Theme.ink)
            }
        } bars: {
            UsageBars(values: values, color: kind.color, unit: unit)
                .frame(height: 24 * unit)
        } total: {
            Text(total, format: .number)
                .conceptFont(15, weight: .semibold, unit: unit, relativeTo: .callout)
                .monospacedDigit()
                .foregroundStyle(Theme.ink)
                .contentTransition(rolls ? .numericText(value: Double(total)) : .identity)
                .animation(rolls ? .snappy(duration: 0.45) : nil, value: total)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .frame(minHeight: 26 * unit)
        // The content keeps its height. The room around it is what gives
        // way: a row is 40 units high where the screen has the height, and
        // down to 33 where it is short.
        .fixedSize(horizontal: false, vertical: true)
        .padding(.vertical, Self.rowMarginFloor * unit)
        .modifier(GivingMargins(most: (Self.rowMargin - Self.rowMarginFloor) * unit))
        // A hairline over every row but the first.
        .overlay(alignment: .top) {
            Rectangle()
                .fill(.white.opacity(kind == ActivityKind.allCases.first ? 0 : 0.06))
                .frame(height: 1)
        }
        // The whole row is the element, the first row like the others:
        // without this its frame would be only what is drawn in it.
        .contentShape(.accessibility, Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(kind.title)
        .accessibilityValue("\(total.formatted()) in \(period.spoken)")
        .accessibilityIdentifier("usage.row.\(kind.code.lowercased())")
    }

    /// One line of the card: what leads it, then the bars' column and the
    /// totals' column, which line up down the card.
    private func line(
        @ViewBuilder lead: () -> some View,
        @ViewBuilder bars: () -> some View,
        @ViewBuilder total: () -> some View
    ) -> some View {
        HStack(spacing: 0) {
            lead()
                .frame(maxWidth: .infinity, alignment: .leading)
            bars()
                .frame(width: barsWidth)
            total()
                .frame(width: 63 * unit, alignment: .trailing)
        }
        .padding(.horizontal, Theme.cardInset * unit)
    }

    /// What stands over the bars: every weekday for the week, a few hours or
    /// dates for the longer rows, and always the last bar, which is now.
    private var marks: [BarMarks.Mark] {
        let last = period.barCount - 1
        switch period {
        case .day:
            // A quarter close to the last bar makes way for its label: four
            // bars as the concept draws them, more where the bars are narrow
            // or the text is large.
            let bar = max(barsWidth, 1) / CGFloat(period.barCount)
            let clear = max(4, Int((markRoom * unit / bar).rounded(.up)))
            // Bar `index` is the hour `index + 1` hours after the current one.
            let quarters = (0..<last).compactMap { index -> BarMarks.Mark? in
                let hour = (currentHour + 1 + index) % SampleDay.hours
                guard hour % 6 == 0, index <= last - clear else { return nil }
                return BarMarks.Mark(bar: index, text: Self.twoDigits(hour), isNow: false)
            }
            return quarters + [BarMarks.Mark(bar: last, text: Self.twoDigits(currentHour), isNow: true)]
        case .week:
            return (0...last).map { index in
                let day = today.adding(days: index - last)
                return BarMarks.Mark(bar: index, text: Self.weekdays[day.weekday - 1], isNow: index == last)
            }
        case .month:
            return stride(from: last % 7, through: last, by: 7).map { index in
                let day = today.adding(days: index - last)
                return BarMarks.Mark(bar: index, text: String(day.day), isNow: index == last)
            }
        }
    }

    private static func twoDigits(_ number: Int) -> String {
        number < 10 ? "0\(number)" : String(number)
    }
}

/// One kind's bars, oldest first. The tallest fills the height, a bar
/// without an entry stays as a faint stub, and the last one, which is still
/// filling, is the brightest.
struct UsageBars: View {
    let values: [Int]
    let color: Color
    let unit: CGFloat

    /// The room between two bars at unit 1: the more bars, the less.
    static func gap(count: Int) -> CGFloat {
        count <= 7 ? 5 : (count <= 24 ? 1.4 : 1.1)
    }

    /// Where bar `index` of `count` starts in `width`, and how wide it is.
    static func span(index: Int, count: Int, width: CGFloat, unit: CGFloat) -> (start: CGFloat, width: CGFloat) {
        let gap = gap(count: count) * unit
        let bar = max((width - CGFloat(count - 1) * gap) / CGFloat(max(count, 1)), 0)
        return (CGFloat(index) * (bar + gap), bar)
    }

    var body: some View {
        Canvas { context, size in
            let most = values.max() ?? 0
            for (index, value) in values.enumerated() {
                let span = Self.span(index: index, count: values.count, width: size.width, unit: unit)
                let height = value > 0
                    ? max(3 * unit, (size.height * CGFloat(value) / CGFloat(most)).rounded())
                    : 2 * unit
                let bar = CGRect(x: span.start, y: size.height - height, width: span.width, height: height)
                let radius = min(3.5 * unit, span.width / 2, height / 2)
                let opacity = value > 0 ? (index == values.count - 1 ? 1 : 0.6) : 0.16
                context.fill(
                    Path(roundedRect: bar, cornerRadius: radius, style: .continuous),
                    with: .color(color.opacity(opacity))
                )
            }
        }
    }
}

/// The small labels over a row of bars, each centred on its bar.
struct BarMarks: View {
    struct Mark: Identifiable {
        /// The bar it stands over, counted from the oldest.
        let bar: Int
        let text: String
        /// Whether it names the bar that is still filling.
        let isNow: Bool

        var id: Int { bar }
    }

    let marks: [Mark]
    /// How many bars the row has.
    let count: Int
    let unit: CGFloat

    var body: some View {
        GeometryReader { room in
            ForEach(marks) { mark in
                let span = UsageBars.span(index: mark.bar, count: count, width: room.size.width, unit: unit)
                Text(mark.text)
                    .conceptFont(9.5, weight: .semibold, design: .monospaced, unit: unit, relativeTo: .caption2)
                    .foregroundStyle(mark.isNow ? Theme.mint : Theme.mute)
                    .fixedSize()
                    .position(x: span.start + span.width / 2, y: room.size.height / 2)
            }
        }
        .accessibilityHidden(true)
    }
}

/// Room above and under a view that opens, up to `most` on each side, where
/// the stack around it has height to spare.
private struct GivingMargins: ViewModifier {
    let most: CGFloat

    func body(content: Content) -> some View {
        VStack(spacing: 0) {
            margin
            content
            margin
        }
    }

    private var margin: some View {
        Spacer(minLength: 0)
            .frame(maxHeight: most)
    }
}
