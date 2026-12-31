import SwiftUI

/// Under the dial: the agent's name, whether it is working and in which
/// tool, and how fresh its last entry is.
struct AgentHeadline: View {
    let agent: SampleAgent
    let session: NowModel.Session
    /// Hours back to the agent's last entry; `nil` when its day is empty.
    let hoursSinceLastEntry: Int?
    /// Whether the last entry lies before midnight, in yesterday's hours.
    let lastEntryWasYesterday: Bool
    let scale: CGFloat
    /// Whether the seconds since the last entry count up on screen.
    let counts: Bool
    let pulses: Bool

    var body: some View {
        VStack(spacing: 0) {
            Text(agent.name)
                .conceptFont(28, weight: .bold, unit: scale, relativeTo: .title)
                .tracking(-0.56 * scale)
                .foregroundStyle(Theme.ink)
                .lineLimit(1)
                .minimumScaleFactor(0.6)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("now.agentName")
            VStack(spacing: 2.7 * scale) {
                HStack(spacing: 7 * scale) {
                    LiveDot(
                        color: agent.isLive ? Theme.mint : Theme.idle,
                        size: 7 * scale,
                        glows: agent.isLive,
                        pulses: pulses && agent.isLive
                    )
                    Text(agent.isLive ? "Working now" : "Idle")
                    Text(verbatim: "·")
                        .foregroundStyle(Theme.faint)
                        .accessibilityHidden(true)
                    Text(agent.tool)
                }
                .conceptFont(14, weight: .medium, unit: scale, relativeTo: .subheadline)
                .foregroundStyle(Theme.ink)
                .lineLimit(1)
                .minimumScaleFactor(0.7)
                detail
                    .conceptFont(12.5, unit: scale, relativeTo: .footnote)
                    .foregroundStyle(Theme.mute)
            }
            .padding(.top, 2.6 * scale)
            .accessibilityElement(children: .combine)
        }
    }

    @ViewBuilder private var detail: some View {
        if agent.isLive, counts {
            TimelineView(.periodic(from: .now, by: 1)) { timeline in
                detailLine(lastEntry(secondsAgo: Int(timeline.date.timeIntervalSince(session.lastEntry))))
            }
        } else if agent.isLive {
            detailLine(lastEntry(secondsAgo: agent.secondsSinceLastEntry))
        } else {
            detailLine(idleLastEntry)
        }
    }

    /// "14 turns in this session · last entry 8 s ago" on one line, or as two
    /// lines broken at the dot when one is too narrow.
    private func detailLine(_ lastEntry: (shown: String, spoken: String)) -> some View {
        let turns = "\(session.turns == 1 ? "1 turn" : "\(session.turns) turns") in \(agent.isLive ? "this" : "its last") session"
        return ViewThatFits(in: .horizontal) {
            Text("\(turns) · \(lastEntry.shown)")
                .lineLimit(1)
            VStack(spacing: 1 * scale) {
                Text(turns)
                Text(lastEntry.shown)
            }
            .multilineTextAlignment(.center)
            .fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(turns), \(lastEntry.spoken)")
    }

    private func lastEntry(secondsAgo: Int) -> (shown: String, spoken: String) {
        let seconds = max(1, secondsAgo)
        if seconds < 90 {
            return ("last entry \(seconds) s ago", "last entry \(seconds == 1 ? "1 second" : "\(seconds) seconds") ago")
        }
        let minutes = seconds / 60
        return ("last entry \(minutes) min ago", "last entry \(minutes == 1 ? "1 minute" : "\(minutes) minutes") ago")
    }

    private var idleLastEntry: (shown: String, spoken: String) {
        guard let hours = hoursSinceLastEntry else {
            return ("no entry in 24 hours", "no entry in 24 hours")
        }
        if lastEntryWasYesterday {
            return ("last entry yesterday", "last entry yesterday")
        }
        if hours == 0 {
            return ("last entry this hour", "last entry this hour")
        }
        return ("last entry \(hours) h ago", "last entry \(hours == 1 ? "1 hour" : "\(hours) hours") ago")
    }
}
