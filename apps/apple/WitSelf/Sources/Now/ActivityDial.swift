import SwiftUI

/// The dial: an agent's last 24 hours as seven rings around its picture.
///
/// Noon is at the top and the day runs clockwise. A hand marks the current
/// local time: the hour it is in is the newest, and the hours fade a little
/// as they get older, round to the one just ahead of the hand. Each ring is
/// one kind of activity on its own scale. To VoiceOver the dial is a single
/// element that speaks the seven counts of those 24 hours.
struct ActivityDial: View {
    let agent: SampleAgent
    let day: SampleDay
    /// The local time as an hour of the day, with its fraction.
    let hour: Double
    let scale: CGFloat
    /// The sample entry that has just arrived, if any.
    let event: SampleModel.SampleEvent?
    /// Whether the dial may move: the pulse round the picture and the flash
    /// of a cell that has just received an entry.
    let animates: Bool

    @State private var flash = Flash(serial: 0, ring: 0, hour: 0)

    private struct Flash: Equatable {
        var serial: Int
        var ring: Int
        var hour: Int
    }

    var body: some View {
        let geometry = DialGeometry(scale: scale)
        ZStack {
            DialFace(day: day, hour: hour, geometry: geometry)
                .frame(width: geometry.canvasSide, height: geometry.canvasSide)
            if animates {
                let color = ActivityKind.allCases[flash.ring].color
                DialCell(geometry: geometry, ring: flash.ring, hour: flash.hour)
                    .fill(color)
                    .shadow(color: color, radius: 6 * scale)
                    .frame(width: geometry.canvasSide, height: geometry.canvasSide)
                    .keyframeAnimator(initialValue: 0.0, trigger: flash.serial) { cell, glow in
                        cell.opacity(glow)
                    } keyframes: { _ in
                        KeyframeTrack {
                            LinearKeyframe(0.9, duration: 0.14)
                            CubicKeyframe(0.0, duration: 1.3)
                        }
                    }
            }
            picture
        }
        .frame(width: geometry.boxSide, height: geometry.boxSide)
        .onChange(of: event) { _, event in
            guard let event, event.agentID == agent.id else { return }
            flash = Flash(serial: flash.serial + 1, ring: event.kind.rawValue, hour: event.hour)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(agent.name), activity in the last 24 hours")
        .accessibilityValue(summary)
        .accessibilityAddTraits([.isImage, .updatesFrequently])
        .accessibilityIdentifier("now.dial")
    }

    private var picture: some View {
        ZStack {
            ring
            AgentPortrait(portrait: agent.portrait)
                .frame(width: 82 * scale, height: 82 * scale)
        }
    }

    @ViewBuilder private var ring: some View {
        let circle = Circle()
            .stroke(Theme.mint, lineWidth: 1.4 * scale)
            .frame(width: 92.4 * scale, height: 92.4 * scale)
        if animates, agent.isLive {
            circle.phaseAnimator([false, true]) { ring, bright in
                ring
                    .opacity(bright ? 1 : 0.5)
                    .shadow(color: Theme.mint.opacity(bright ? 0.7 : 0), radius: 5 * scale)
            } animation: { _ in
                .easeInOut(duration: 1.5)
            }
        } else {
            circle.opacity(0.6)
        }
    }

    /// The seven counts of the 24 hours, in the fixed order, for VoiceOver.
    private var summary: String {
        let counts = day.totalCounts
        let parts = ActivityKind.allCases.map { $0.spoken(counts[$0.rawValue]) }
        return "Last 24 hours: " + parts.joined(separator: ", ") + "."
    }
}

/// The dial's measures at one scale. The numbers are the concept's.
struct DialGeometry: Equatable, Sendable {
    let scale: CGFloat

    var outerRadius: CGFloat { 140 * scale }
    private var ringWidth: CGFloat { 10.5 * scale }
    private var ringGap: CGFloat { 2.5 * scale }

    /// The side of the square the dial takes up in a layout: rings and hour labels.
    var boxSide: CGFloat { 2 * (outerRadius + 19 * scale) }
    /// The side of the square it draws in: the glow and the "now" label reach further out.
    var canvasSide: CGFloat { 2 * (outerRadius + 36 * scale) }

    /// A point `radius` from `center`, `degrees` clockwise from the top.
    func point(from center: CGPoint, radius: CGFloat, degrees: Double) -> CGPoint {
        let angle = (degrees - 90) * .pi / 180
        return CGPoint(x: center.x + radius * cos(angle), y: center.y + radius * sin(angle))
    }

    /// Degrees clockwise from the top for an hour of the day: noon is up.
    static func degrees(forHour hour: Double) -> Double {
        (hour - 12) * 15
    }

    /// The cell of one hour in one ring; ring 0 is the outermost.
    func cell(ring: Int, hour: Int, center: CGPoint) -> Path {
        let outer = outerRadius - CGFloat(ring) * (ringWidth + ringGap)
        let inner = outer - ringWidth
        let start = Angle.degrees(Self.degrees(forHour: Double(hour)) + 1.1 - 90)
        let end = Angle.degrees(Self.degrees(forHour: Double(hour + 1)) - 1.1 - 90)
        var path = Path()
        // With y pointing down, "clockwise: false" runs clockwise on screen.
        path.addArc(center: center, radius: outer, startAngle: start, endAngle: end, clockwise: false)
        path.addArc(center: center, radius: inner, startAngle: end, endAngle: start, clockwise: true)
        path.closeSubpath()
        return path
    }
}

/// One cell as a shape, for the flash over the dial face.
private struct DialCell: Shape {
    let geometry: DialGeometry
    let ring: Int
    let hour: Int

    func path(in rect: CGRect) -> Path {
        geometry.cell(ring: ring, hour: hour, center: CGPoint(x: rect.midX, y: rect.midY))
    }
}

/// The drawn part of the dial: cells, their glow, hour labels and the hand.
private struct DialFace: View {
    /// How much of its strength a cell keeps at an age in hours: all of it
    /// in the hour the hand is in, 0.55 in the oldest. The loss grows with
    /// the square of the age, so the newer half of the day keeps most of it.
    private static func strength(atAge age: Int) -> Double {
        let older = Double(age) / Double(SampleDay.hours - 1)
        return 1 - 0.45 * older * older
    }

    let day: SampleDay
    let hour: Double
    let geometry: DialGeometry

    var body: some View {
        Canvas { context, size in
            let center = CGPoint(x: size.width / 2, y: size.height / 2)
            let scale = geometry.scale
            let currentHour = Int(hour)

            var lit: [(path: Path, shading: GraphicsContext.Shading)] = []
            var glowing: [(path: Path, shading: GraphicsContext.Shading)] = []
            // The cells without an entry, by age.
            var empty = [Path](repeating: Path(), count: SampleDay.hours)
            for kind in ActivityKind.allCases {
                for cellHour in 0..<SampleDay.hours {
                    let path = geometry.cell(ring: kind.rawValue, hour: cellHour, center: center)
                    let value = day.intensity(kind, at: cellHour)
                    // How many hours back the cell lies: 0 for the hour the
                    // hand is in, 23 for the one just ahead of it.
                    let age = (currentHour - cellHour + SampleDay.hours) % SampleDay.hours
                    if value > 0 {
                        let opacity = (0.28 + 0.72 * value) * Self.strength(atAge: age)
                        let shading = GraphicsContext.Shading.color(kind.color.opacity(opacity))
                        lit.append((path, shading))
                        if value > 0.5 {
                            glowing.append((path, shading))
                        }
                    } else {
                        empty[age].addPath(path)
                    }
                }
            }

            // The busiest cells glow: one soft layer under everything. An
            // older cell is fainter, and so is its glow.
            var glow = context
            glow.opacity = 0.8
            glow.addFilter(.blur(radius: 5 * scale))
            glow.drawLayer { layer in
                for cell in glowing {
                    layer.fill(cell.path, with: cell.shading)
                }
            }

            for (age, cells) in empty.enumerated() {
                context.fill(cells, with: .color(.white.opacity(0.055 * Self.strength(atAge: age))))
            }
            let edge = StrokeStyle(lineWidth: scale, lineJoin: .round)
            for cell in lit {
                context.fill(cell.path, with: cell.shading)
                context.stroke(cell.path, with: cell.shading, style: edge)
            }

            // Hour labels at the four quarters; one makes way for the hand's label.
            let handDegrees = DialGeometry.degrees(forHour: hour)
            let labelFont = Font.system(size: max(8, 9.5 * scale), design: .monospaced)
            for (text, degrees) in [("12", 0.0), ("18", 90.0), ("00", 180.0), ("06", 270.0)] {
                var apart = abs(handDegrees - degrees).truncatingRemainder(dividingBy: 360)
                if apart > 180 { apart = 360 - apart }
                guard apart > 14 else { continue }
                context.draw(
                    Text(text).font(labelFont).foregroundStyle(Theme.faint),
                    at: geometry.point(from: center, radius: geometry.outerRadius + 15 * scale, degrees: degrees)
                )
            }

            // The hand, from the picture's ring to just past the outer ring.
            let tip = geometry.point(from: center, radius: geometry.outerRadius + 7 * scale, degrees: handDegrees)
            var hand = Path()
            hand.move(to: geometry.point(from: center, radius: 48.5 * scale, degrees: handDegrees))
            hand.addLine(to: tip)
            context.stroke(hand, with: .color(Theme.mint), style: StrokeStyle(lineWidth: 1.6 * scale, lineCap: .round))
            let halo = 7 * scale
            context.fill(
                Path(ellipseIn: CGRect(x: tip.x - halo, y: tip.y - halo, width: 2 * halo, height: 2 * halo)),
                with: .color(Theme.mint.opacity(0.28))
            )
            let dot = 3.4 * scale
            context.fill(
                Path(ellipseIn: CGRect(x: tip.x - dot, y: tip.y - dot, width: 2 * dot, height: 2 * dot)),
                with: .color(Theme.mint)
            )
            context.draw(
                Text("now")
                    .font(.system(size: max(8, 9.5 * scale), weight: .bold, design: .monospaced))
                    .foregroundStyle(Theme.mint),
                at: geometry.point(from: center, radius: geometry.outerRadius + 21 * scale, degrees: handDegrees)
            )
        }
    }
}
