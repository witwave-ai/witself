import SwiftUI

/// The size of each week's work as a bar, and a diamond under every week with
/// a release. The card leads with one week: the current one, or the one
/// tapped.
struct WeeksCard: View {
    let history: WorkHistory
    /// The day it is for the person who looks.
    let today: CalendarDay
    /// The width of the chart.
    let width: CGFloat
    /// The height of the tallest bar.
    let plot: CGFloat
    let unit: CGFloat

    @State private var chosen: CalendarDay?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    private var columns: WeekColumns {
        WeekColumns(count: history.weeks.count, width: width, unit: unit)
    }

    /// The place of the week the card leads with.
    private var lead: Int {
        history.weeks.firstIndex { $0.monday == chosen } ?? history.weeks.count - 1
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(title: "Work each week", detail: "lines changed", unit: unit)
            LeadFigure(number: WorkHistory.rounded(history.weeks[lead].lines), words: words, unit: unit, rolls: !reduceMotion)
                .padding(.top, 3 * unit)
            bars
                .padding(.top, 10 * unit)
            releases
                .padding(.top, 7 * unit)
            MonthMarks(history: history, columns: columns)
                .padding(.top, 5 * unit)
            HStack(spacing: 6 * unit) {
                ReleaseMark(unit: unit)
                Text("a week with a release")
                    .chartMark(unit: unit)
            }
            .padding(.top, 6 * unit)
        }
        .progressCard(unit: unit)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Work each week")
        .accessibilityValue(spoken)
        .accessibilityAdjustableAction { direction in
            switch direction {
            case .increment: choose(lead + 1)
            case .decrement: choose(lead - 1)
            @unknown default: break
            }
        }
        .accessibilityIdentifier("progress.weeks")
    }

    private var words: String {
        let monday = history.weeks[lead].monday
        let isNow = (0..<7).contains { monday.adding(days: $0) == today }
        return isNow ? "this week so far" : "week of \(monday.monthAndDay(short: true))"
    }

    private var spoken: String {
        let week = history.weeks[lead]
        let releases = week.releases == 1 ? "1 release" : "\(week.releases) releases"
        return "\(WorkHistory.rounded(week.lines).formatted()) lines changed, \(words), \(releases)"
    }

    private func choose(_ week: Int) {
        guard history.weeks.indices.contains(week) else { return }
        withAnimation(reduceMotion ? nil : .snappy(duration: 0.35)) {
            chosen = history.weeks[week].monday
        }
    }

    // MARK: The chart

    private var most: Int { max(history.weeks.map(\.lines).max() ?? 0, 1) }

    private func height(_ lines: Int) -> CGFloat {
        CGFloat(lines) / CGFloat(most) * plot
    }

    private var bars: some View {
        let columns = columns
        let scale = Self.scaleLine(most)
        let line = plot - height(scale)
        let name = 48 * unit
        let clear = room(for: name, over: height(scale))
        return ZStack(alignment: .topLeading) {
            Canvas { context, size in
                context.fill(Path(CGRect(x: 0, y: line, width: size.width, height: 1)), with: .color(.white.opacity(0.10)))
                for (index, week) in history.weeks.enumerated() {
                    let tall = week.lines > 0 ? max(height(week.lines), 3 * unit) : 0
                    let bar = CGRect(x: columns.start(index), y: plot - tall, width: columns.mark, height: tall)
                    let radius = min(3 * unit, tall)
                    context.fill(
                        UnevenRoundedRectangle(topLeadingRadius: radius, topTrailingRadius: radius, style: .continuous)
                            .path(in: bar),
                        with: .color(index == lead ? Theme.accent : Theme.bar)
                    )
                }
                context.fill(
                    Path(CGRect(x: 0, y: plot, width: size.width, height: 1)),
                    with: .color(.white.opacity(0.16))
                )
            }
            Text(scale, format: .number)
                .chartMark(unit: unit)
                .padding(.horizontal, clear == nil ? 4 * unit : 0)
                .background {
                    // With bars behind it at every place, it stands on a
                    // ground of its own.
                    if clear == nil {
                        Capsule().fill(Theme.background.opacity(0.85))
                    }
                }
                .frame(width: name, alignment: .trailing)
                .offset(x: clear ?? width - name, y: line - 15 * unit)
            busiest
        }
        // The words keep the size the chart has room for; the figure above
        // it, which reads any week out, grows with the text size.
        .dynamicTypeSize(...DynamicTypeSize.large)
        .frame(width: width, height: plot + 1)
        .contentShape(Rectangle())
        .gesture(SpatialTapGesture().onEnded { tap in
            let week = columns.week(at: tap.location.x)
            // A second tap goes back to the current week.
            choose(week == lead ? history.weeks.count - 1 : week)
        })
    }

    /// The name of the busiest week beside its bar, where there is room.
    @ViewBuilder private var busiest: some View {
        let peak = history.weeks.firstIndex { $0.lines == most } ?? 0
        let wide = 132 * unit
        let taken = Int((wide / columns.pitch).rounded(.up))
        let limit = plot - 36 * unit
        let right = peak + 1
        let left = peak - taken
        if peak != history.weeks.count - 1 {
            if isClear(right..<(right + taken), under: limit) {
                busiestWords(peak, alignment: .leading)
                    .frame(width: wide, alignment: .leading)
                    .offset(x: columns.start(right) + 4 * unit)
            } else if isClear(left..<peak, under: limit) {
                busiestWords(peak, alignment: .trailing)
                    .frame(width: wide, alignment: .trailing)
                    .offset(x: columns.start(peak) - wide - 5 * unit)
            }
        }
    }

    private func busiestWords(_ peak: Int, alignment: HorizontalAlignment) -> some View {
        let week = history.weeks[peak]
        return VStack(alignment: alignment, spacing: 0) {
            Text(WorkHistory.rounded(week.lines), format: .number)
                .conceptFont(14, weight: .semibold, unit: unit, relativeTo: .subheadline)
                .foregroundStyle(Theme.ink)
            Text("busiest, week of \(week.monday.monthAndDay(short: true))")
                .chartMark(unit: unit)
        }
    }

    private var releases: some View {
        ZStack(alignment: .topLeading) {
            Color.clear
            ForEach(Array(history.weeks.enumerated()), id: \.element.id) { index, week in
                if week.releases > 0 {
                    ReleaseMark(unit: unit)
                        .offset(x: columns.start(index) + columns.mark / 2 - 4.5 * unit)
                }
            }
        }
        .frame(width: width, height: 9 * unit)
    }

    /// Whether the bars of `weeks`, all of them on show, stay under `limit`.
    private func isClear(_ weeks: Range<Int>, under limit: CGFloat) -> Bool {
        weeks.lowerBound >= 0 && weeks.upperBound <= history.weeks.count
            && history.weeks[weeks].allSatisfy { height($0.lines) < limit }
    }

    /// Where a label of `wide` stands clear of every bar that reaches over
    /// `limit`: as far to the right as it can, or nowhere.
    private func room(for wide: CGFloat, over limit: CGFloat) -> CGFloat? {
        let taken = Int((wide / columns.pitch).rounded(.up))
        return stride(from: history.weeks.count - taken, through: 0, by: -1)
            .first { isClear($0..<($0 + taken), under: limit) }
            .map { CGFloat($0 + taken) * columns.pitch - wide }
    }

    /// A round number for the one line across the chart: 1, 2 or 5 and
    /// zeros, somewhat below the tallest bar.
    static func scaleLine(_ most: Int) -> Int {
        var step = 1
        while step * 10 <= most * 6 / 10 { step *= 10 }
        return [5, 2, 1].map { $0 * step }.first { $0 <= most * 6 / 10 } ?? step
    }
}
