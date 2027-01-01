import SwiftUI

/// The near-black green ground of the app. Wide layouts add the concept's
/// faint dot grid, fading out towards the edges.
struct StageBackground: View {
    var showsGrid = false

    var body: some View {
        Theme.background
            .overlay {
                if showsGrid {
                    DotGrid()
                }
            }
            .ignoresSafeArea()
            .accessibilityHidden(true)
    }
}

private struct DotGrid: View {
    var body: some View {
        Canvas { context, size in
            let pitch: CGFloat = 22
            var dots = Path()
            for x in stride(from: pitch / 2, through: size.width, by: pitch) {
                for y in stride(from: pitch / 2, through: size.height, by: pitch) {
                    dots.addEllipse(in: CGRect(x: x - 1, y: y - 1, width: 2, height: 2))
                }
            }
            context.fill(dots, with: .color(Theme.mint.opacity(0.09)))
        }
        .mask {
            EllipticalGradient(
                stops: [
                    .init(color: .black, location: 0.1),
                    .init(color: .black.opacity(0), location: 0.78),
                ],
                center: UnitPoint(x: 0.5, y: 0.45),
                startRadiusFraction: 0,
                endRadiusFraction: 0.72
            )
        }
    }
}

/// The soft light behind the dial: mint at the centre, or another colour, a
/// breath of cyan, gone before the edge.
struct DialGlow: View {
    var color: Color = Theme.mint

    var body: some View {
        Rectangle()
            .fill(
                EllipticalGradient(
                    stops: [
                        .init(color: color.opacity(0.20), location: 0),
                        .init(color: Theme.cyan.opacity(0.07), location: 0.58),
                        .init(color: Theme.cyan.opacity(0), location: 0.74),
                    ],
                    center: .center,
                    startRadiusFraction: 0,
                    endRadiusFraction: 0.5
                )
            )
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

/// The violet light behind the lower cards.
struct CardGlow: View {
    var body: some View {
        Rectangle()
            .fill(
                EllipticalGradient(
                    stops: [
                        .init(color: Theme.violet.opacity(0.16), location: 0),
                        .init(color: Theme.violet.opacity(0), location: 0.72),
                    ],
                    center: .center,
                    startRadiusFraction: 0,
                    endRadiusFraction: 0.5
                )
            )
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

/// The blue light in the top corner of the Usage screen.
struct UsageGlow: View {
    var body: some View {
        Rectangle()
            .fill(
                EllipticalGradient(
                    stops: [
                        .init(color: Theme.blue.opacity(0.16), location: 0),
                        .init(color: Theme.blue.opacity(0), location: 0.72),
                    ],
                    center: .center,
                    startRadiusFraction: 0,
                    endRadiusFraction: 0.5
                )
            )
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}
