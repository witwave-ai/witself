import SwiftUI

/// The Progress screen: how much work goes on in the public Witself
/// repository. The days with finished work, the size of each week's work and
/// its releases, the parts of the product it went into, and the latest.
struct ProgressScreen: View {
    let report: ProgressReport
    /// The moment the words on screen, such as "today", are relative to.
    let now: Date
    /// Whether it is asking for newer numbers, and what kept them away the
    /// last time.
    let isChecking: Bool
    let trouble: FeedTrouble?
    /// When GitHub last answered with its numbers.
    let checkedAt: Date?
    let refresh: () async -> Void
    private let history: WorkHistory

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    init(
        report: ProgressReport,
        now: Date,
        isChecking: Bool = false,
        trouble: FeedTrouble? = nil,
        checkedAt: Date? = nil,
        refresh: @escaping () async -> Void = {}
    ) {
        self.report = report
        self.now = now
        self.isChecking = isChecking
        self.trouble = trouble
        self.checkedAt = checkedAt
        self.refresh = refresh
        history = WorkHistory(report)
    }

    var body: some View {
        GeometryReader { window in
            let layout = ProgressLayout(size: window.size, safeAreaTop: window.safeAreaInsets.top)
            ZStack(alignment: .top) {
                StageBackground(showsGrid: layout.isWide)
                // An overlay, so that the glow, which is wider than a phone,
                // takes no part in the layout.
                Color.clear
                    .overlay(alignment: .top) {
                        TopGlow()
                            .frame(width: max(620 * layout.unit, window.size.width * 1.5), height: 460 * layout.unit)
                            .offset(y: -170 * layout.unit - window.safeAreaInsets.top)
                    }
                    .allowsHitTesting(false)
                ScrollView(.vertical) {
                    FittedPage(height: window.size.height) {
                        page(layout)
                    }
                }
                .refreshable { await refresh() }
                .tint(Theme.accent)
                .scrollIndicators(.hidden)
                .scrollClipDisabled()
                StatusBarShade(height: window.safeAreaInsets.top)
            }
        }
        // As in the WitSelf app: no larger than this.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
    }

    private func page(_ layout: ProgressLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 10 * unit) {
            header(unit)
            if let trouble {
                FeedNotice(
                    trouble: trouble,
                    madeAt: report.generatedAt,
                    now: now,
                    isChecking: isChecking,
                    unit: unit,
                    retry: refresh
                )
                .transition(.opacity.combined(with: .scale(scale: 0.97, anchor: .top)))
            }
            TotalsStrip(
                report: report,
                lately: history.lately,
                isCurrent: report.isCurrent(today: CalendarDay(now)),
                latelyName: report.lately(today: CalendarDay(now)),
                unit: unit
            )
            // How much: the days, then the weeks.
            DaysCard(history: history, width: layout.chartWidth, unit: unit)
            WeeksCard(
                history: history,
                today: CalendarDay(now),
                width: layout.chartWidth,
                plot: (layout.isWide ? 132 : 112) * unit,
                unit: unit
            )
            // What: the parts, then the latest.
            PartsCard(parts: report.parts, days: report.lately(today: CalendarDay(now)), unit: unit)
            LatestCard(
                entries: Array(report.latest.prefix(layout.isWide ? 10 : 6)),
                now: now,
                isWide: layout.isWide,
                unit: unit
            )
            source(unit)
                .padding(.top, 4 * unit)
        }
        .frame(width: layout.contentWidth)
        // New numbers roll in, and the cards make room for a notice.
        .animation(motion, value: report)
        .animation(motion, value: trouble)
        // Every part keeps its own height: the page scrolls where the window
        // is shorter.
        .fixedSize(horizontal: false, vertical: true)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    private var motion: Animation? {
        reduceMotion ? nil : .smooth(duration: 0.45)
    }

    // MARK: Parts

    private func header(_ unit: CGFloat) -> some View {
        HStack(spacing: 8 * unit) {
            ScreenTitle(title: "Progress", identifier: "progress.title", unit: unit, isSample: false)
                .layoutPriority(1)
            Spacer(minLength: 0)
            StatusPill(
                lastChange: report.latest.first { $0.kind == .change }.map { Moment.short($0.at, now: now) },
                isChecking: isChecking,
                isCurrent: trouble == nil,
                unit: unit
            )
            .animation(reduceMotion ? nil : .smooth(duration: 0.25), value: isChecking)
        }
        .padding(.leading, 2 * unit)
    }

    /// Where the numbers come from and how old they are, and the app's
    /// version.
    private func source(_ unit: CGFloat) -> some View {
        VStack(spacing: 3 * unit) {
            Text("From the public Witself repository, as of \(Moment.words(report.generatedAt, now: now))")
                .accessibilityIdentifier("progress.source")
            if let checkedAt {
                Text("Last checked \(Moment.words(checkedAt, now: now))")
                    .accessibilityIdentifier("progress.checked")
            }
            if let version = AppVersion.text {
                Text(version)
                    .accessibilityIdentifier("progress.version")
            }
        }
        .conceptFont(12, unit: unit, relativeTo: .caption)
        .foregroundStyle(Theme.mute)
        .multilineTextAlignment(.center)
        .frame(maxWidth: .infinity)
    }
}

/// The light behind the title: amber at its centre, a breath of orange, gone
/// before the edge.
private struct TopGlow: View {
    var body: some View {
        Rectangle()
            .fill(
                EllipticalGradient(
                    stops: [
                        .init(color: Theme.amber.opacity(0.17), location: 0),
                        .init(color: Theme.orange.opacity(0.07), location: 0.58),
                        .init(color: Theme.orange.opacity(0), location: 0.74),
                    ],
                    center: .center,
                    startRadiusFraction: 0,
                    endRadiusFraction: 0.5
                )
            )
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

/// The pill at the end of the title row: that the app is asking for newer
/// numbers, or else when the last change was finished.
private struct StatusPill: View {
    let lastChange: String?
    let isChecking: Bool
    /// Whether the numbers are GitHub's newest, as far as is known.
    let isCurrent: Bool
    let unit: CGFloat

    var body: some View {
        if isChecking || lastChange != nil {
            HStack(spacing: 7 * unit) {
                if isChecking {
                    ProgressView()
                        .controlSize(.mini)
                        .tint(Theme.accent)
                } else {
                    // It stops glowing where the numbers may be behind.
                    LiveDot(color: isCurrent ? Theme.accent : Theme.mute, size: 7 * unit, glows: isCurrent)
                }
                Text(isChecking ? "Updating…" : "Last change \(lastChange ?? "")")
                    .conceptFont(13, weight: .semibold, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(Theme.ink)
                    .contentTransition(.opacity)
            }
            .lineLimit(1)
            .minimumScaleFactor(0.7)
            .padding(.horizontal, 12 * unit)
            .frame(minHeight: 32 * unit)
            .background(.white.opacity(0.08), in: Capsule())
            .overlay {
                Capsule().strokeBorder(.white.opacity(0.09), lineWidth: 1)
            }
            .dynamicTypeSize(...DynamicTypeSize.xLarge)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(isChecking ? "Updating" : "Last change \(lastChange ?? "")")
            .accessibilityIdentifier(isChecking ? "progress.updating" : "progress.last")
        }
    }
}

#Preview("Progress") {
    ProgressScreen(report: .bundled, now: .now)
        .preferredColorScheme(.dark)
}

#Preview("No connection") {
    ProgressScreen(report: .bundled, now: .now, trouble: .offline)
        .preferredColorScheme(.dark)
}
