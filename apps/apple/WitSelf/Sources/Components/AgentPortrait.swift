import SwiftUI

/// An agent's picture: one of the four vector drawings of the concept, on a
/// round, softly lit ground. It fills the smaller side of its frame.
struct AgentPortrait: View {
    let portrait: SampleAgent.Portrait

    var body: some View {
        Canvas { context, size in
            let side = min(size.width, size.height)
            context.translateBy(x: (size.width - side) / 2, y: (size.height - side) / 2)
            let disc = Path(ellipseIn: CGRect(x: 0, y: 0, width: side, height: side))
            context.fill(disc, with: Self.ground(portrait, side: side))
            context.clip(to: disc)
            switch portrait {
            case .owl:
                // Drawn around the centre of an 82-point disc.
                context.translateBy(x: side / 2, y: side / 2)
                context.scaleBy(x: side / 82, y: side / 82)
                Self.drawOwl(in: &context)
            case .moon:
                context.scaleBy(x: side / 40, y: side / 40)
                Self.drawMoon(in: &context)
            case .fish:
                context.scaleBy(x: side / 40, y: side / 40)
                Self.drawFish(in: &context)
            case .bird:
                context.scaleBy(x: side / 40, y: side / 40)
                Self.drawBird(in: &context)
            }
        }
        .accessibilityHidden(true)
    }

    /// The ground: lit from above the centre, as in the concept
    /// (centre at 50 % / 30 %, radius 80 % of the disc).
    private static func ground(_ portrait: SampleAgent.Portrait, side: CGFloat) -> GraphicsContext.Shading {
        let colors: (UInt32, UInt32) = switch portrait {
        case .owl: (0x23695A, 0x0A211B)
        case .moon: (0x4A3C9C, 0x15103A)
        case .fish: (0x256AA6, 0x0A1D33)
        case .bird: (0x8A4F35, 0x2A150C)
        }
        return .radialGradient(
            Gradient(colors: [Color(hex: colors.0), Color(hex: colors.1)]),
            center: CGPoint(x: 0.5 * side, y: 0.3 * side),
            startRadius: 0,
            endRadius: 0.8 * side
        )
    }

    private static func circle(_ x: CGFloat, _ y: CGFloat, _ radius: CGFloat) -> Path {
        Path(ellipseIn: CGRect(x: x - radius, y: y - radius, width: 2 * radius, height: 2 * radius))
    }

    private static func ellipse(_ x: CGFloat, _ y: CGFloat, _ rx: CGFloat, _ ry: CGFloat) -> Path {
        Path(ellipseIn: CGRect(x: x - rx, y: y - ry, width: 2 * rx, height: 2 * ry))
    }

    private static func polygon(_ points: [(CGFloat, CGFloat)]) -> Path {
        var path = Path()
        path.addLines(points.map { CGPoint(x: $0.0, y: $0.1) })
        path.closeSubpath()
        return path
    }

    private static func drawOwl(in context: inout GraphicsContext) {
        let feather = Color(hex: 0xEEF5F2)
        let shade = Color(hex: 0xA9C2BA)

        // Body and wings.
        context.fill(ellipse(0, 24, 27, 30), with: .color(Color(hex: 0xDFEAE6)))
        var left = Path()
        left.move(to: CGPoint(x: -27, y: 20))
        left.addCurve(to: CGPoint(x: -12, y: 50), control1: CGPoint(x: -26, y: 33), control2: CGPoint(x: -21, y: 43))
        left.addLine(to: CGPoint(x: -36, y: 50))
        left.closeSubpath()
        context.fill(left, with: .color(shade))
        var right = Path()
        right.move(to: CGPoint(x: 27, y: 20))
        right.addCurve(to: CGPoint(x: 12, y: 50), control1: CGPoint(x: 26, y: 33), control2: CGPoint(x: 21, y: 43))
        right.addLine(to: CGPoint(x: 36, y: 50))
        right.closeSubpath()
        context.fill(right, with: .color(shade))

        // Ears and head.
        context.fill(polygon([(-23, -13), (-27, -31), (-10, -22)]), with: .color(feather))
        context.fill(polygon([(23, -13), (27, -31), (10, -22)]), with: .color(feather))
        context.fill(ellipse(0, -4, 26, 22), with: .color(feather))

        // Eyes.
        for x in [-10.5, 10.5] as [CGFloat] {
            context.fill(circle(x, -5, 9.6), with: .color(Color(hex: 0x0D2A23)))
            context.fill(circle(x, -5, 6.2), with: .color(Theme.mint))
            context.fill(circle(x, -5, 2.9), with: .color(Color(hex: 0x06120F)))
            context.fill(circle(x + 1.8, -6.9, 1.1), with: .color(.white))
        }

        // Beak and chest marks.
        context.fill(polygon([(0, 2), (-4.2, 8), (0, 13.4), (4.2, 8)]), with: .color(Color(hex: 0xEDBF67)))
        var marks = Path()
        for (x, y) in [(-8, 27), (2, 27), (-3, 35)] as [(CGFloat, CGFloat)] {
            marks.move(to: CGPoint(x: x, y: y))
            marks.addLine(to: CGPoint(x: x + 3, y: y + 3))
            marks.addLine(to: CGPoint(x: x + 6, y: y))
        }
        context.stroke(marks, with: .color(shade), style: StrokeStyle(lineWidth: 1.8, lineCap: .round, lineJoin: .round))
    }

    private static func drawMoon(in context: inout GraphicsContext) {
        let cream = Color(hex: 0xF4E9C9)
        context.fill(circle(19, 20, 9.5), with: .color(cream))
        context.fill(circle(23.6, 17.2, 8.4), with: .color(Color(hex: 0x2C2267)))
        context.fill(circle(29, 11, 1.1), with: .color(cream))
        context.fill(circle(31, 24, 0.8), with: .color(cream))
    }

    private static func drawFish(in context: inout GraphicsContext) {
        let scales = Color(hex: 0xA9D6FF)
        context.fill(ellipse(18, 20.5, 9.5, 5.6), with: .color(scales))
        context.fill(polygon([(26, 20.5), (33.5, 15.3), (33.5, 25.7)]), with: .color(scales))
        context.fill(circle(13.6, 19, 1.25), with: .color(Color(hex: 0x0A1D33)))
    }

    private static func drawBird(in context: inout GraphicsContext) {
        let plumage = Color(hex: 0xF3C9A5)
        context.fill(circle(18.5, 22, 8.3), with: .color(plumage))
        context.fill(circle(23.5, 15.2, 5.3), with: .color(plumage))
        context.fill(polygon([(28.2, 14.2), (33.4, 15.9), (28.2, 17.8)]), with: .color(Color(hex: 0xEDBF67)))
        context.fill(circle(24.8, 14.3, 1), with: .color(Color(hex: 0x24120B)))
        var wing = Path()
        wing.move(to: CGPoint(x: 12.5, y: 22.5))
        wing.addCurve(to: CGPoint(x: 22.5, y: 22.5), control1: CGPoint(x: 15.5, y: 25.7), control2: CGPoint(x: 19.5, y: 25.7))
        context.stroke(wing, with: .color(Color(hex: 0xD39B72)), style: StrokeStyle(lineWidth: 1.7, lineCap: .round))
    }
}
