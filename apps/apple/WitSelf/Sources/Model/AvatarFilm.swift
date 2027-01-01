import Foundation

/// The life of an avatar as a film: one scene for each version. First what
/// is new draws itself, on the day the version was put on; then the days go
/// by until the next one.
///
/// The same life is a ring, one arc for each version, as long as the
/// version was worn. Every place on the ring is a moment of the film, so
/// dragging along the ring is winding the film, and every day shows the
/// portrait of that day drawn in full.
struct AvatarFilm: Equatable, Sendable {
    struct Scene: Equatable, Sendable {
        /// When the scene starts and how long it is, in seconds.
        let start: Double
        let length: Double
        /// How long what is new takes to draw itself.
        let drawing: Double
        /// The arc of the ring, as shares of the whole life.
        let arc: ClosedRange<Double>
        /// The days of it, counted back from today.
        let firstDaysAgo: Int
        let lastDaysAgo: Int

        /// How many days the version was worn.
        var days: Int { firstDaysAgo - lastDaysAgo }
    }

    /// What there is to see at one moment.
    struct Moment: Equatable, Sendable {
        /// Which version.
        let index: Int
        /// How much of what is new has been drawn, 0 ... 1.
        let drawn: Double
        /// The place on the ring, 0 ... 1.
        let life: Double
        let daysAgo: Int
    }

    private static let firstDrawing = 2.6
    private static let laterDrawing = 1.3
    private static let wearing = 1.4
    /// The least share of the ring a version gets: one put on today has to
    /// be seen and touched as well.
    private static let leastShare = 0.04

    let scenes: [Scene]

    /// - Parameter versions: the oldest first.
    init(_ versions: [AvatarVersion]) {
        precondition(!versions.isEmpty)
        let ends = versions.dropFirst().map(\.daysAgo) + [0]
        let days = zip(versions, ends).map { Double(max($0.daysAgo - $1, 0)) }
        let least = max(days.reduce(0, +), 1) * Self.leastShare
        let weights = days.map { max($0, least) }
        let whole = weights.reduce(0, +)

        var scenes: [Scene] = []
        var start = 0.0
        var life = 0.0
        for (index, version) in versions.enumerated() {
            let drawing = index == 0 ? Self.firstDrawing : Self.laterDrawing
            let end = index == versions.count - 1 ? 1 : min(life + weights[index] / whole, 1)
            scenes.append(Scene(
                start: start,
                length: drawing + Self.wearing,
                drawing: drawing,
                arc: life...end,
                firstDaysAgo: version.daysAgo,
                lastDaysAgo: ends[index]
            ))
            start += drawing + Self.wearing
            life = end
        }
        self.scenes = scenes
    }

    /// How long the film is, in seconds.
    var length: Double {
        scenes[scenes.count - 1].start + scenes[scenes.count - 1].length
    }

    func moment(at time: Double) -> Moment {
        let index = scenes.lastIndex { $0.start <= time } ?? 0
        let scene = scenes[index]
        let passed = min(max(time - scene.start, 0), scene.length)
        let share = Self.ease(max(passed - scene.drawing, 0) / (scene.length - scene.drawing))
        return Moment(
            index: index,
            drawn: min(passed / scene.drawing, 1),
            life: scene.arc.lowerBound + (scene.arc.upperBound - scene.arc.lowerBound) * share,
            daysAgo: scene.firstDaysAgo - Int((Double(scene.days) * share).rounded())
        )
    }

    /// The moment of the film at a place on the ring.
    func time(atLife life: Double) -> Double {
        let scene = scenes.first { life <= $0.arc.upperBound } ?? scenes[scenes.count - 1]
        let size = scene.arc.upperBound - scene.arc.lowerBound
        let share = size > 0 ? min(max((life - scene.arc.lowerBound) / size, 0), 1) : 1
        return scene.start + scene.drawing + (scene.length - scene.drawing) * Self.unease(share)
    }

    /// The moment that stands for a version: the day it was put on, drawn
    /// in full. The newest one's is the end of the film, which is today.
    func time(showing index: Int) -> Double {
        index >= scenes.count - 1 ? length : scenes[index].start + scenes[index].drawing
    }

    /// The days set off slowly and arrive slowly.
    private static func ease(_ x: Double) -> Double {
        x < 0.5 ? 2 * x * x : 1 - 2 * (1 - x) * (1 - x)
    }

    /// The way back from `ease`.
    private static func unease(_ y: Double) -> Double {
        y < 0.5 ? (y / 2).squareRoot() : 1 - ((1 - y) / 2).squareRoot()
    }
}

/// Where the film of an agent's avatar stands: at rest, or playing since a
/// moment. It holds for that agent alone: any other agent's film stands at
/// its end, which is today.
struct AvatarPlayback: Equatable {
    private var agentID: SampleAgent.ID?
    private var position = 0.0
    private(set) var startedAt: Date?

    init() {}

    init(agentID: SampleAgent.ID, position: Double) {
        self.agentID = agentID
        self.position = position
    }

    func time(for id: SampleAgent.ID, in film: AvatarFilm, at date: Date) -> Double {
        guard agentID == id else { return film.length }
        let played = startedAt.map { max(date.timeIntervalSince($0), 0) } ?? 0
        return min(position + played, film.length)
    }

    func isPlaying(_ id: SampleAgent.ID) -> Bool {
        agentID == id && startedAt != nil
    }

    /// Plays on from where the film stands, or from its start when it has
    /// reached its end.
    mutating func play(_ id: SampleAgent.ID, in film: AvatarFilm, at date: Date) {
        let time = time(for: id, in: film, at: date)
        position = time >= film.length ? 0 : time
        agentID = id
        startedAt = date
    }

    /// Holds the film at `time`.
    mutating func hold(_ id: SampleAgent.ID, at time: Double) {
        agentID = id
        position = time
        startedAt = nil
    }
}
