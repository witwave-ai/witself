import SwiftUI

/// A hub at work: what it runs on in the middle, one arc around that for
/// each of its parts, and its agents on spokes. Light runs along the spokes
/// of the agents that are working. A tap on an agent opens it; a tap on the
/// hub sends a wave out to all of them.
struct HubStage: View {
    let hub: SampleHub
    let agents: [SampleAgent]
    /// Whether anything moves. Without it the hub is a still picture.
    let moves: Bool
    let show: (SampleAgent) -> Void

    /// The moment a still picture shows.
    private static let stillTime = 4.3
    /// How long a wave takes to leave the hub, in seconds.
    private static let waveLength = 1.1

    /// When the hub was last tapped.
    @State private var tapped: Date?

    var body: some View {
        GeometryReader { room in
            let wheel = HubWheel(size: room.size, agents: agents.count)
            TimelineView(.animation(minimumInterval: 1.0 / 40, paused: !moves)) { timeline in
                let time = moves ? timeline.date.timeIntervalSinceReferenceDate : Self.stillTime
                let wave = tapped.map { timeline.date.timeIntervalSince($0) / Self.waveLength } ?? 1
                ZStack {
                    Canvas { context, _ in
                        drawOrbit(wheel, in: context, at: time)
                        drawSpokes(wheel, in: context, at: time)
                        drawCore(wheel, in: context, at: time)
                        if moves, (0..<1).contains(wave) {
                            draw(wave: wave, wheel, in: context)
                        }
                    }
                    .contentShape(Circle())
                    .onTapGesture {
                        tapped = .now
                    }
                    .accessibilityHidden(true)
                    Image(systemName: hub.kind.symbol)
                        .font(.system(size: wheel.core * 0.82, weight: .medium))
                        .foregroundStyle(Theme.ink)
                        .shadow(color: hub.kind.color, radius: wheel.core * 0.3)
                        .position(wheel.center)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                    ForEach(Array(agents.enumerated()), id: \.element.id) { index, agent in
                        button(agent, wheel)
                            .position(wheel.point(wheel.angle(of: index, at: time), at: wheel.orbit))
                    }
                }
            }
        }
        .sensoryFeedback(.impact(flexibility: .soft), trigger: tapped) { _, _ in moves }
    }

    private func button(_ agent: SampleAgent, _ wheel: HubWheel) -> some View {
        let side = 2 * wheel.portrait
        return Button {
            show(agent)
        } label: {
            AgentPortrait(agent: agent)
                .opacity(agent.isLive ? 1 : 0.62)
                .frame(width: side, height: side)
                .background(Theme.background, in: Circle())
                .overlay {
                    Circle()
                        .strokeBorder(agent.isLive ? Theme.mint : .white.opacity(0.16), lineWidth: agent.isLive ? 2 : 1)
                        .padding(-3.5)
                }
                .shadow(color: Theme.mint.opacity(agent.isLive ? 0.55 : 0), radius: wheel.portrait * 0.3)
                .frame(width: max(side, 44), height: max(side, 44))
                .contentShape(Circle())
        }
        .buttonStyle(HubAgentStyle())
        .accessibilityLabel(agent.name)
        .accessibilityValue("\(agent.isLive ? "Working now" : "Idle"), \(agent.tool)")
        .accessibilityHint("Shows the agent on the Now screen")
        .accessibilityIdentifier("hub.agent.\(agent.id)")
    }

    // MARK: Drawing

    private func drawOrbit(_ wheel: HubWheel, in context: GraphicsContext, at time: Double) {
        let color = hub.kind.color
        context.fill(
            wheel.circle(wheel.orbit),
            with: .radialGradient(
                Gradient(colors: [color.opacity(0.16), color.opacity(0.03)]),
                center: wheel.center,
                startRadius: 0,
                endRadius: wheel.orbit
            )
        )
        context.stroke(wheel.circle(wheel.orbit), with: .color(color.opacity(0.22)), lineWidth: 1)
        // A fine dial turns slowly between the core and the agents.
        let middle = (wheel.parts + wheel.orbit - wheel.portrait) / 2
        context.stroke(
            wheel.circle(middle),
            with: .color(color.opacity(0.3)),
            style: StrokeStyle(lineWidth: 1, lineCap: .round, dash: [1, 7], dashPhase: -(time * 4).truncatingRemainder(dividingBy: 8))
        )
    }

    private func drawSpokes(_ wheel: HubWheel, in context: GraphicsContext, at time: Double) {
        let inner = wheel.parts + wheel.reach * 0.03
        let outer = wheel.orbit - wheel.portrait - 3
        for (index, agent) in agents.enumerated() {
            let angle = wheel.angle(of: index, at: time)
            var spoke = Path()
            spoke.move(to: wheel.point(angle, at: inner))
            spoke.addLine(to: wheel.point(angle, at: outer))
            context.stroke(
                spoke,
                with: .color(hub.kind.color.opacity(agent.isLive ? 0.5 : 0.2)),
                style: StrokeStyle(lineWidth: agent.isLive ? 1.6 : 1, lineCap: .round)
            )
            guard agent.isLive else { continue }
            // Two lights come in and one goes out. Each is the colour of a
            // kind of activity, another one on every trip.
            for lane in 0..<3 {
                let trip = time * 0.42 + Double(lane) / 3 + Double(index) * 0.17
                let along = trip - trip.rounded(.down)
                let kinds = ActivityKind.allCases
                let kind = kinds[abs(Int(trip.rounded(.down)) &* 5 &+ lane &* 3 &+ index) % kinds.count]
                let share = lane == 1 ? along : 1 - along
                let spot = wheel.point(angle, at: inner + (outer - inner) * share)
                let light = sin(.pi * along)
                for (radius, strength) in [(wheel.reach * 0.036, 0.3), (wheel.reach * 0.018, 1.0)] {
                    context.fill(
                        Path(ellipseIn: CGRect(
                            x: spot.x - radius, y: spot.y - radius, width: 2 * radius, height: 2 * radius
                        )),
                        with: .color(kind.color.opacity(strength * light))
                    )
                }
            }
        }
    }

    private func drawCore(_ wheel: HubWheel, in context: GraphicsContext, at time: Double) {
        let color = hub.kind.color
        // It breathes.
        let breath = 0.5 + 0.5 * sin(time * 1.3)
        context.fill(
            wheel.circle(wheel.core * 2.1),
            with: .radialGradient(
                Gradient(colors: [color.opacity(0.34 + 0.16 * breath), color.opacity(0)]),
                center: wheel.center,
                startRadius: wheel.core * 0.7,
                endRadius: wheel.core * 2.1
            )
        )
        context.fill(wheel.circle(wheel.core), with: .color(Theme.background))
        context.fill(
            wheel.circle(wheel.core),
            with: .linearGradient(
                Gradient(colors: [color.opacity(0.55), color.opacity(0.16)]),
                startPoint: CGPoint(x: wheel.center.x, y: wheel.center.y - wheel.core),
                endPoint: CGPoint(x: wheel.center.x, y: wheel.center.y + wheel.core)
            )
        )
        context.stroke(wheel.circle(wheel.core), with: .color(color.opacity(0.7)), lineWidth: 1)
        for index in hub.parts.indices {
            context.stroke(
                wheel.arc(ofPart: index, among: hub.parts.count, turn: time * 0.12),
                with: .color(color),
                style: StrokeStyle(lineWidth: wheel.reach * 0.022, lineCap: .round)
            )
        }
    }

    private func draw(wave: Double, _ wheel: HubWheel, in context: GraphicsContext) {
        let eased = 1 - (1 - wave) * (1 - wave)
        context.stroke(
            wheel.circle(wheel.core + (wheel.reach - wheel.core) * eased),
            with: .color(hub.kind.color.opacity(0.9 * (1 - wave))),
            lineWidth: 1 + 5 * (1 - wave)
        )
    }
}

/// An agent gives a little under a finger.
private struct HubAgentStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .scaleEffect(configuration.isPressed ? 0.9 : 1)
            .animation(.snappy(duration: 0.18), value: configuration.isPressed)
    }
}
