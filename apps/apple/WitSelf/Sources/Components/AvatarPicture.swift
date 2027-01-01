import SwiftUI

/// An agent's avatar as it is today. It fills the smaller side of its frame.
struct AgentPortrait: View {
    let agent: SampleAgent

    var body: some View {
        AvatarPicture(version: agent.avatar[agent.avatar.count - 1])
    }
}

/// One version of an avatar on its round ground.
struct AvatarPicture: View {
    let version: AvatarVersion

    var body: some View {
        Canvas { context, size in
            let side = min(size.width, size.height)
            let frame = CGRect(x: (size.width - side) / 2, y: (size.height - side) / 2, width: side, height: side)
            AvatarSketch(version).draw(in: context, frame: frame)
        }
        .accessibilityHidden(true)
    }
}

/// A version of an avatar ready to be drawn: whole, or at any point of the
/// way there from the version before it.
struct AvatarSketch {
    /// The circle of the canvas that is shown.
    private static let ground = CGRect(x: 36, y: 36, width: 440, height: 440)

    private struct Part {
        let shape: AvatarShape
        /// When it draws itself, as a part of the whole drawing. `nil` for
        /// a shape that stands already.
        var window: ClosedRange<Double>?
        /// It was there before, and goes.
        var leaves = false
    }

    private let parts: [Part]

    /// - Parameter previous: the version it takes over from: what the two
    ///   share stands still. Without one, every shape is new.
    init(_ version: AvatarVersion, after previous: AvatarVersion? = nil) {
        let before = Set((previous?.layers ?? []).joined())
        let now = Set(version.layers.joined())
        let count = now.subtracting(before).count
        // The new shapes draw themselves one after the other, overlapping.
        let size = max(0.34, 1.6 / (Double(count) + 0.6))
        let step = count > 1 ? (1 - min(size, 1)) / Double(count - 1) : 0
        var parts: [Part] = []
        var number = 0
        for layer in AvatarLayer.allCases {
            for shape in previous?.layers[layer.rawValue] ?? [] where !now.contains(shape) {
                parts.append(Part(shape: shape, leaves: true))
            }
            for shape in version.layers[layer.rawValue] {
                var part = Part(shape: shape)
                if !before.contains(shape) {
                    let start = Double(number) * step
                    part.window = start...(start + min(size, 1))
                    number += 1
                }
                parts.append(part)
            }
        }
        self.parts = parts
    }

    /// - Parameter drawn: how much of the way there is done, 0 ... 1.
    func draw(in context: GraphicsContext, frame: CGRect, drawn: Double = 1) {
        var context = context
        context.clip(to: Path(ellipseIn: frame))
        context.translateBy(x: frame.minX, y: frame.minY)
        context.scaleBy(x: frame.width / Self.ground.width, y: frame.height / Self.ground.height)
        context.translateBy(x: -Self.ground.minX, y: -Self.ground.minY)
        for part in parts {
            if part.leaves {
                let left = 1 - drawn / 0.35
                if left > 0 {
                    draw(part.shape, in: context, outline: 1, colour: 1, opacity: left)
                }
            } else if let window = part.window, drawn < 1 {
                let share = (drawn - window.lowerBound) / (window.upperBound - window.lowerBound)
                guard share > 0 else { continue }
                if part.shape.line == nil {
                    draw(part.shape, in: context, outline: 1, colour: 1, opacity: Self.ease(share))
                } else {
                    // The outline runs ahead, the colour follows.
                    draw(
                        part.shape,
                        in: context,
                        outline: Self.ease(share * 1.7),
                        colour: Self.ease((share - 0.42) / 0.5),
                        opacity: 1
                    )
                }
            } else {
                draw(part.shape, in: context, outline: 1, colour: 1, opacity: 1)
            }
        }
    }

    private func draw(
        _ shape: AvatarShape,
        in context: GraphicsContext,
        outline: Double,
        colour: Double,
        opacity: Double
    ) {
        if let fill = shape.fill, colour > 0 {
            context.fill(shape.path, with: .color(Color(hex: fill, opacity: colour * opacity)))
        }
        if let line = shape.line, outline > 0 {
            context.stroke(
                outline < 1 ? shape.path.trimmedPath(from: 0, to: outline) : shape.path,
                with: .color(Color(hex: line, opacity: opacity)),
                style: StrokeStyle(lineWidth: shape.lineWidth, lineCap: .round, lineJoin: .round)
            )
        }
    }

    /// Slow at both ends. What lies outside 0 ... 1 counts as the end.
    private static func ease(_ share: Double) -> Double {
        let x = min(max(share, 0), 1)
        return x < 0.5 ? 2 * x * x : 1 - 2 * (1 - x) * (1 - x)
    }
}
