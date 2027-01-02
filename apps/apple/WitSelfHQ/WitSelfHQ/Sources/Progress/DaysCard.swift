import SwiftUI

/// Every day as a small square, a column for each week: the more lines
/// changed that day, the brighter. A tap on a square reads the day out.
struct DaysCard: View {
    let history: WorkHistory
    /// The width of the chart.
    let width: CGFloat
    let unit: CGFloat

    @State private var chosen: CalendarDay?

    private var columns: WeekColumns {
        WeekColumns(count: history.weeks.count, width: width, unit: unit)
    }

    /// Squares as far as the width and a screen's height allow.
    private var rowHeight: CGFloat {
        max(min(columns.pitch, 22 * unit), 13.2 * unit)
    }

    private var corner: CGFloat {
        min(columns.mark, rowHeight) * 0.26
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(title: title, unit: unit)
            LeadFigure(number: history.active, words: "of \(history.span) days brought finished work", unit: unit)
                .padding(.top, 3 * unit)
            squares
                .padding(.top, 5 * unit)
            MonthMarks(history: history, columns: columns)
                .padding(.top, 4 * unit)
            legend
                .padding(.top, 5 * unit)
        }
        .progressCard(unit: unit)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(title)
        .accessibilityValue("\(history.active) of \(history.span) days brought finished work, \(reading) changed")
        .accessibilityAdjustableAction { direction in
            switch direction {
            case .increment: move(by: 1)
            case .decrement: move(by: -1)
            @unknown default: break
            }
        }
        .accessibilityIdentifier("progress.days")
    }

    private var title: String {
        history.isWhole
            ? "Every day since \(history.first.monthAndDay(short: false))"
            : "The last \(history.weeks.count) weeks"
    }

    private var squares: some View {
        let columns = columns
        let lead = lead
        return Canvas { context, _ in
            for (index, week) in history.weeks.enumerated() {
                for (row, day) in week.days.enumerated() {
                    guard let day else { continue }
                    let square = CGRect(
                        x: columns.start(index),
                        y: CGFloat(row) * rowHeight + unit,
                        width: columns.mark,
                        height: rowHeight - 2 * unit
                    )
                    let shape = Path(roundedRect: square, cornerRadius: corner, style: .continuous)
                    context.fill(shape, with: .color(Theme.ramp[day.level]))
                    if day.day == lead?.day {
                        context.stroke(shape, with: .color(Theme.ink), lineWidth: 1.5 * unit)
                    }
                }
            }
        }
        .frame(width: width, height: 7 * rowHeight)
        .contentShape(Rectangle())
        .gesture(SpatialTapGesture().onEnded { tap in
            let row = min(max(Int(tap.location.y / rowHeight), 0), 6)
            let day = history.weeks[columns.week(at: tap.location.x)].days[row]?.day
            chosen = day == chosen ? nil : day
        })
    }

    private var legend: some View {
        HStack(spacing: 4 * unit) {
            Text(reading)
                .chartMark(unit: unit)
            Spacer(minLength: 0)
            Text("less")
                .chartMark(unit: unit)
            ForEach(1..<Theme.ramp.count, id: \.self) { level in
                RoundedRectangle(cornerRadius: 2.6 * unit, style: .continuous)
                    .fill(Theme.ramp[level])
                    .frame(width: 11 * unit, height: 11 * unit)
            }
            Text("more")
                .chartMark(unit: unit)
        }
    }

    private var days: [WorkHistory.Day] {
        history.weeks.flatMap(\.days).compactMap { $0 }
    }

    /// The chosen day, or the last one: also where newer numbers have moved
    /// the chosen one off the chart.
    private var lead: WorkHistory.Day? {
        days.first { $0.day == chosen } ?? history.last
    }

    /// That day in what the colours stand for.
    private var reading: String {
        guard let day = lead else { return "" }
        let lines = WorkHistory.rounded(day.lines)
        return "\(day.day.monthAndDay(short: true)): \(lines.formatted()) \(lines == 1 ? "line" : "lines")"
    }

    private func move(by step: Int) {
        let days = days
        guard let place = days.firstIndex(where: { $0.day == lead?.day }),
              days.indices.contains(place + step) else { return }
        chosen = days[place + step].day
    }
}

extension WorkHistory {
    /// The last day on show.
    var last: Day? {
        weeks.last?.days.compactMap { $0 }.last
    }
}
