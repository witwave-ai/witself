import SwiftUI

/// The layers of an avatar, in the order they are painted. They are
/// Witself's own. The first two are who the agent is, and stay as they are
/// while it evolves; the others are what it picks up on the way.
enum AvatarLayer: Int, CaseIterable, Sendable {
    case background, identity, attire, expression, experience

    /// What the screen calls a change of the layer.
    var changed: String {
        switch self {
        case .background: "Background changed"
        case .identity: "Face changed"
        case .attire: "Attire changed"
        case .expression: "Expression changed"
        case .experience: "Experience changed"
        }
    }
}

/// One shape of an avatar on its canvas of 512 by 512.
struct AvatarShape: Hashable, Sendable {
    /// The shape as written, which also tells two shapes apart.
    private let source: String
    let path: Path
    /// Colours as `0xRRGGBB`.
    let fill: UInt32?
    let line: UInt32?
    let lineWidth: Double

    /// A path from the commands `M`, `L`, `C` and `Z` with absolute
    /// coordinates, as an SVG writes them.
    init(_ commands: String, fill: UInt32? = nil, line: UInt32? = nil, lineWidth: Double = 0) {
        source = commands
        path = Path(commands: commands)
        self.fill = fill
        self.line = line
        self.lineWidth = lineWidth
    }

    init(
        circleAt x: Double, _ y: Double, radius: Double,
        fill: UInt32? = nil, line: UInt32? = nil, lineWidth: Double = 0
    ) {
        source = "circle \(x) \(y) \(radius)"
        path = Path(ellipseIn: CGRect(x: x - radius, y: y - radius, width: 2 * radius, height: 2 * radius))
        self.fill = fill
        self.line = line
        self.lineWidth = lineWidth
    }

    static func == (one: AvatarShape, other: AvatarShape) -> Bool {
        one.source == other.source && one.fill == other.fill
            && one.line == other.line && one.lineWidth == other.lineWidth
    }

    func hash(into hasher: inout Hasher) {
        hasher.combine(source)
        hasher.combine(fill)
        hasher.combine(line)
        hasher.combine(lineWidth)
    }
}

/// One version of an agent's avatar. A version never changes: an agent that
/// evolves puts on a new one.
struct AvatarVersion: Hashable, Sendable {
    /// How many days ago the agent put it on.
    let daysAgo: Int
    /// The agent's own description of it.
    let words: String
    /// The AI tool that drew it.
    let tool: String
    /// The shapes of each layer, by `AvatarLayer`.
    let layers: [[AvatarShape]]

    init(daysAgo: Int, words: String, tool: String, layers: [[AvatarShape]]) {
        precondition(layers.count == AvatarLayer.allCases.count)
        self.daysAgo = daysAgo
        self.words = words
        self.tool = tool
        self.layers = layers
    }

    /// The layers that differ from `previous`.
    func changes(since previous: AvatarVersion) -> [AvatarLayer] {
        AvatarLayer.allCases.filter { layers[$0.rawValue] != previous.layers[$0.rawValue] }
    }
}

extension Path {
    /// Reads the path commands `M`, `L`, `C` and `Z`. Each letter stands
    /// right before its first number, and all numbers are apart by spaces.
    fileprivate init(commands: String) {
        self.init()
        var command: Character = "M"
        var numbers: [CGFloat] = []
        func point(_ index: Int) -> CGPoint {
            CGPoint(x: numbers[index], y: numbers[index + 1])
        }
        func finish(_ path: inout Path) {
            switch command {
            case "M" where numbers.count == 2:
                path.move(to: point(0))
            case "L" where numbers.count.isMultiple(of: 2):
                for index in stride(from: 0, to: numbers.count, by: 2) {
                    path.addLine(to: point(index))
                }
            case "C" where numbers.count.isMultiple(of: 6):
                for index in stride(from: 0, to: numbers.count, by: 6) {
                    path.addCurve(to: point(index + 4), control1: point(index), control2: point(index + 2))
                }
            case "Z" where numbers.isEmpty:
                path.closeSubpath()
            default:
                assertionFailure("unreadable path: \(commands)")
            }
            numbers = []
        }
        for (index, part) in commands.split(separator: " ").enumerated() {
            var rest = part
            if let letter = rest.first, letter.isLetter {
                if index > 0 {
                    finish(&self)
                }
                command = letter
                rest = rest.dropFirst()
            }
            if let number = Double(rest) {
                numbers.append(number)
            }
        }
        finish(&self)
    }
}
