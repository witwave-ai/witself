import SwiftUI

/// The Avatar screen: one agent's portrait as it is today and as it was.
/// The ring around it is the avatar's life so far, and playing it back
/// draws every version out of the one before. There is nothing to change
/// here: an agent draws its own avatar.
/// Everything shown is built-in sample data.
struct AvatarScreen: View {
    let model: SampleModel
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var playback: AvatarPlayback

    init(model: SampleModel) {
        self.model = model
        var playback = AvatarPlayback()
        if let share = model.options.filmShare {
            let agent = model.selected
            playback.hold(agent.id, at: AvatarFilm(agent.avatar).length * share)
        }
        _playback = State(initialValue: playback)
    }

    /// The agent on screen. Choosing another here chooses it on the other
    /// screens as well.
    private var selection: Binding<SampleAgent.ID> {
        Binding {
            model.selectedID
        } set: { id in
            withAnimation(reduceMotion ? nil : .easeInOut(duration: 0.28)) {
                model.selectedID = id
            }
        }
    }

    var body: some View {
        GeometryReader { window in
            let layout = PageLayout(
                size: window.size,
                safeAreaTop: window.safeAreaInsets.top,
                columnHeight: 706,
                wideHeight: 392
            )
            ZStack(alignment: .top) {
                StageBackground(showsGrid: layout.showsGrid)
                ScrollView(.vertical) {
                    FittedPage(height: window.size.height, startsAtTop: layout.startsAtTop) {
                        if layout.isWide {
                            columns(layout)
                        } else {
                            column(layout)
                        }
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
                .scrollIndicators(.hidden)
                .scrollClipDisabled()
                StatusBarShade(height: window.safeAreaInsets.top)
            }
        }
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
        .task(id: playback) {
            await stopAtTheEnd()
        }
    }

    // MARK: The film

    private var film: AvatarFilm {
        AvatarFilm(model.selected.avatar)
    }

    private var isPlaying: Bool {
        playback.isPlaying(model.selectedID)
    }

    /// The moment of the film on screen. For someone who asked for less
    /// motion a playing film goes from version to version, each drawn in
    /// full from the start.
    private func time(at date: Date) -> Double {
        let film = film
        let time = playback.time(for: model.selectedID, in: film, at: date)
        return reduceMotion && isPlaying ? film.time(showing: film.moment(at: time).index) : time
    }

    private func hold(at time: Double) {
        playback.hold(model.selectedID, at: time)
    }

    private func playOrPause() {
        let now = Date.now
        if isPlaying {
            hold(at: time(at: now))
        } else {
            playback.play(model.selectedID, in: film, at: now)
        }
    }

    /// Puts the film at rest when it has played to its end.
    private func stopAtTheEnd() async {
        let id = model.selectedID
        let film = film
        guard playback.isPlaying(id) else { return }
        let left = film.length - playback.time(for: id, in: film, at: .now)
        try? await Task.sleep(for: .seconds(max(left, 0)))
        guard !Task.isCancelled else { return }
        playback.hold(id, at: film.length)
    }

    // MARK: Arrangements

    /// One column: the stage takes the room the cards leave it.
    private func column(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            header(unit)
                .padding(.leading, 2 * unit)
            stage(layout)
                .padding(.top, 6 * unit)
            cards(unit)
                .padding(.top, 12 * unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    /// Two columns under one header: the stage on the left, the cards on
    /// the right.
    private func columns(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            header(unit)
            HStack(alignment: .center, spacing: layout.columnGap) {
                stage(layout)
                    .frame(width: layout.columnWidth)
                cards(unit)
                    .frame(width: layout.columnWidth)
            }
            .padding(.top, 6 * unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    // MARK: Parts

    private func header(_ unit: CGFloat) -> some View {
        HStack(spacing: 8 * unit) {
            ScreenTitle(title: "Avatar", identifier: "avatar.title", unit: unit)
            Spacer(minLength: 0)
            AgentMenu(agents: model.agents, selection: selection, identifier: "avatar.agentMenu", unit: unit)
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    /// The portrait in its ring, and the day it shows.
    private func stage(_ layout: PageLayout) -> some View {
        let unit = layout.unit
        let agent = model.selected
        let film = film
        return TimelineView(.animation(paused: !isPlaying)) { timeline in
            let moment = film.moment(at: time(at: timeline.date))
            VStack(spacing: 0) {
                AvatarStage(agent: agent, film: film, moment: moment) { life in
                    hold(at: film.time(atLife: life))
                }
                .frame(
                    minHeight: 220 * unit,
                    idealHeight: 220 * unit,
                    maxHeight: 344 * unit
                )
                .accessibilityElement(children: .ignore)
                .accessibilityLabel("\(agent.name)'s avatar")
                .accessibilityValue(spoken(moment))
                .accessibilityAddTraits(.isImage)
                .accessibilityAdjustableAction { direction in
                    step(direction, from: moment.index)
                }
                .accessibilityIdentifier("avatar.stage")
                .background {
                    DialGlow()
                        .frame(width: 530 * unit, height: 470 * unit)
                }
                day(moment, film: film, unit: unit)
                    .padding(.top, 5 * unit)
            }
        }
    }

    private func day(_ moment: AvatarFilm.Moment, film: AvatarFilm, unit: CGFloat) -> some View {
        let scene = film.scenes[moment.index]
        let isNewest = moment.index == film.scenes.count - 1
        let worn = scene.days == 1 ? "1 day" : "\(scene.days) days"
        return VStack(spacing: 2 * unit) {
            Text(moment.daysAgo == 0 ? "Today" : model.today.adding(days: -moment.daysAgo).monthDayAndYear)
                .conceptFont(23, weight: .bold, unit: unit, relativeTo: .title2)
                .monospacedDigit()
                .foregroundStyle(Theme.ink)
            Text("Version \(moment.index + 1) of \(film.scenes.count) · worn \(worn)\(isNewest ? " so far" : "")")
                .conceptFont(13.5, unit: unit, relativeTo: .footnote)
                .foregroundStyle(Theme.mute)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
        .fixedSize(horizontal: false, vertical: true)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("avatar.day")
    }

    /// The cards change only from version to version: they look at the film
    /// a few times a second.
    private func cards(_ unit: CGFloat) -> some View {
        let agent = model.selected
        let film = film
        return TimelineView(.animation(minimumInterval: 0.1, paused: !isPlaying)) { timeline in
            let index = film.moment(at: time(at: timeline.date)).index
            VStack(spacing: 10 * unit) {
                AvatarVersionCard(agent: agent, index: index, today: model.today, unit: unit)
                AvatarEvolutionCard(
                    agent: agent,
                    index: index,
                    isPlaying: isPlaying,
                    today: model.today,
                    unit: unit,
                    choose: { hold(at: film.time(showing: $0)) },
                    play: playOrPause
                )
            }
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    // MARK: VoiceOver

    private func spoken(_ moment: AvatarFilm.Moment) -> String {
        let version = model.selected.avatar[moment.index]
        let since = model.today.adding(days: -version.daysAgo).monthAndDay(short: false)
        return "Version \(moment.index + 1) of \(model.selected.avatar.count), since \(since)"
    }

    private func step(_ direction: AccessibilityAdjustmentDirection, from index: Int) {
        let film = film
        switch direction {
        case .increment: hold(at: film.time(showing: min(index + 1, film.scenes.count - 1)))
        case .decrement: hold(at: film.time(showing: max(index - 1, 0)))
        @unknown default: break
        }
    }
}

#Preview("Avatar") {
    AvatarScreen(model: SampleModel())
        .preferredColorScheme(.dark)
}
