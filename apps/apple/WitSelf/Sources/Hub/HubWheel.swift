import SwiftUI

/// The geometry of a hub: its core in the middle, the ring of its parts
/// around that, and its agents on an orbit with a spoke to each.
struct HubWheel {
    let center: CGPoint
    /// From the center to the outermost edge of an agent's picture and its
    /// light.
    let reach: CGFloat
    /// The core's radius.
    let core: CGFloat
    /// The radius of the ring of parts.
    let parts: CGFloat
    /// The radius of the orbit the agents stand on.
    let orbit: CGFloat
    /// The radius of an agent's picture.
    let portrait: CGFloat
    private let count: Int

    init(size: CGSize, agents count: Int) {
        self.count = count
        center = CGPoint(x: size.width / 2, y: size.height / 2)
        reach = max(min(size.width, size.height) / 2, 1)
        core = reach * 0.235
        parts = reach * 0.32
        // Many agents stand closer together, and are drawn smaller.
        let room = count > 1 ? sin(.pi / Double(count)) * 0.62 : 1
        portrait = reach * min(0.205, room)
        orbit = reach * 0.95 - portrait
    }

    /// The direction of an agent, in radians from the right, clockwise. The
    /// first stands at the upper left. Each sways a little, on its own beat.
    func angle(of index: Int, at time: Double) -> Double {
        let share = 2 * Double.pi / Double(max(count, 1))
        let first = count == 1 ? -Double.pi / 2 : -Double.pi / 2 - share / 2
        return first + Double(index) * share + 0.045 * sin(time * 0.55 + Double(index) * 1.9)
    }

    func point(_ angle: Double, at distance: CGFloat) -> CGPoint {
        CGPoint(x: center.x + distance * cos(angle), y: center.y + distance * sin(angle))
    }

    func circle(_ radius: CGFloat) -> Path {
        Path(ellipseIn: CGRect(x: center.x - radius, y: center.y - radius, width: 2 * radius, height: 2 * radius))
    }

    /// The arc of one of the hub's `total` parts, turned on by `turn`.
    func arc(ofPart index: Int, among total: Int, turn: Double) -> Path {
        let share = 2 * Double.pi / Double(max(total, 1))
        let gap = total > 1 ? 0.2 : 0
        let start = -Double.pi / 2 + Double(index) * share + gap / 2 + turn
        var path = Path()
        path.addArc(
            center: center,
            radius: parts,
            startAngle: .radians(start),
            endAngle: .radians(start + share - gap),
            clockwise: false
        )
        return path
    }
}
