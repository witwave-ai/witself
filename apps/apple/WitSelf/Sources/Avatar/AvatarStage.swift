import SwiftUI

/// The portrait in the middle of its life: a ring with one arc for each
/// version, as long as the version was worn, lit up to the moment shown.
/// A finger on the ring winds the film to that day.
struct AvatarStage: View {
    let agent: SampleAgent
    let film: AvatarFilm
    let moment: AvatarFilm.Moment
    /// Winds the film to a place on the ring, 0 ... 1.
    let wind: (Double) -> Void

    /// Where the finger was last, while it drags along the ring.
    @State private var lastLife: Double?
    /// Whether a finger is on the ring. The system takes it back even where
    /// it breaks the drag off, which ends no gesture.
    @GestureState private var isWinding = false

    var body: some View {
        GeometryReader { room in
            let ring = LifeRing(size: room.size)
            Canvas { context, _ in
                drawRing(ring, in: context)
                drawPortrait(ring, in: context)
                drawHandle(ring, in: context)
            }
            // Only the ring takes the finger: the page still scrolls from
            // the portrait, where it scrolls at all.
            .contentShape(.interaction, RingBand(ring: ring), eoFill: true)
            .gesture(
                DragGesture(minimumDistance: 0)
                    .updating($isWinding) { _, isWinding, _ in isWinding = true }
                    .onChanged { drag in
                        let life = ring.life(at: drag.location, after: lastLife)
                        lastLife = life
                        wind(life)
                    }
                    .onEnded { _ in lastLife = nil }
            )
        }
        .onChange(of: isWinding) {
            if !isWinding {
                lastLife = nil
            }
        }
        // A tick for every version a finger comes to.
        .sensoryFeedback(.selection, trigger: moment.index) { _, _ in lastLife != nil }
    }

    private func drawRing(_ ring: LifeRing, in context: GraphicsContext) {
        for (index, scene) in film.scenes.enumerated() {
            // A hair of room between two arcs.
            let gap = index == film.scenes.count - 1 ? 0 : LifeRing.gap
            let arc = scene.arc.lowerBound...max(scene.arc.upperBound - gap, scene.arc.lowerBound)
            let style = StrokeStyle(lineWidth: ring.lineWidth, lineCap: .round)
            context.stroke(ring.arc(arc), with: .color(Theme.mint.opacity(index == moment.index ? 0.34 : 0.15)), style: style)
            guard index <= moment.index else { continue }
            let lit = ring.arc(arc.lowerBound...min(max(moment.life, arc.lowerBound), arc.upperBound))
            if index == moment.index {
                var glow = context
                glow.addFilter(.blur(radius: ring.lineWidth * 0.8))
                glow.stroke(lit, with: .color(Theme.mint.opacity(0.55)), style: style)
            }
            context.stroke(lit, with: .color(Theme.mint.opacity(index == moment.index ? 1 : 0.5)), style: style)
        }
    }

    private func drawPortrait(_ ring: LifeRing, in context: GraphicsContext) {
        let frame = ring.portrait
        let disc = Path(ellipseIn: frame)
        // What the portrait draws itself on.
        context.fill(disc, with: .color(Color(hex: 0x0C1D18)))
        let previous = moment.index > 0 ? agent.avatar[moment.index - 1] : nil
        AvatarSketch(agent.avatar[moment.index], after: previous)
            .draw(in: context, frame: frame, drawn: moment.drawn)
        context.stroke(disc, with: .color(.white.opacity(0.16)), lineWidth: 1)
        // A new version sends out a ring of light.
        if moment.index > 0, moment.drawn < 1 {
            let reach = (ring.radius - frame.width / 2) * 0.8 * moment.drawn
            context.stroke(
                Path(ellipseIn: frame.insetBy(dx: -reach, dy: -reach)),
                with: .color(Theme.mint.opacity(0.8 * (1 - moment.drawn))),
                lineWidth: 0.5 + 2.5 * (1 - moment.drawn)
            )
        }
    }

    private func drawHandle(_ ring: LifeRing, in context: GraphicsContext) {
        let point = ring.point(moment.life)
        for (radius, colour) in [(ring.handle, Theme.mint.opacity(0.28)), (ring.handle * 0.58, Color(hex: 0xEAFFF8))] {
            let dot = CGRect(x: point.x - radius, y: point.y - radius, width: 2 * radius, height: 2 * radius)
            context.fill(Path(ellipseIn: dot), with: .color(colour))
        }
    }
}

/// The geometry of the ring: it starts just right of the top, where the
/// first version was put on, and ends just left of it, which is today.
struct LifeRing {
    /// The room between two arcs, as a share of the life.
    static let gap = 0.012
    private static let start = 8.0
    private static let sweep = 344.0

    let center: CGPoint
    let radius: CGFloat
    let lineWidth: CGFloat
    /// The radius of the handle with its glow.
    let handle: CGFloat
    /// The square the portrait's disc fills.
    let portrait: CGRect

    init(size: CGSize) {
        let side = min(size.width, size.height)
        center = CGPoint(x: size.width / 2, y: size.height / 2)
        handle = side * 0.038
        radius = max(side / 2 - handle, 1)
        lineWidth = side * 0.02
        let disc = radius * 0.805
        portrait = CGRect(x: center.x - disc, y: center.y - disc, width: 2 * disc, height: 2 * disc)
    }

    private static func degrees(_ life: Double) -> Double {
        start + sweep * life
    }

    func point(_ life: Double) -> CGPoint {
        let angle = (Self.degrees(life) - 90) * .pi / 180
        return CGPoint(x: center.x + radius * cos(angle), y: center.y + radius * sin(angle))
    }

    func arc(_ part: ClosedRange<Double>) -> Path {
        var path = Path()
        path.addArc(
            center: center,
            radius: radius,
            startAngle: .degrees(Self.degrees(part.lowerBound) - 90),
            endAngle: .degrees(Self.degrees(part.upperBound) - 90),
            clockwise: false
        )
        return path
    }

    /// The place on the ring nearest to a finger. A drag does not jump over
    /// the opening at the top: past either end it stays at that end.
    func life(at point: CGPoint, after last: Double?) -> Double {
        var degrees = atan2(point.x - center.x, center.y - point.y) * 180 / .pi
        if degrees < 0 {
            degrees += 360
        }
        let life = min(max((degrees - Self.start) / Self.sweep, 0), 1)
        if let last, abs(life - last) > 0.5 {
            return last > 0.5 ? 1 : 0
        }
        return life
    }
}

/// The band around the ring that takes a finger.
private struct RingBand: Shape {
    let ring: LifeRing

    func path(in rect: CGRect) -> Path {
        let inner = ring.portrait.width / 2
        let outer = max(ring.radius + 22, inner)
        var path = Path()
        for radius in [inner, outer] {
            path.addEllipse(in: CGRect(
                x: ring.center.x - radius, y: ring.center.y - radius, width: 2 * radius, height: 2 * radius
            ))
        }
        return path
    }
}
