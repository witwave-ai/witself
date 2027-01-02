import SwiftUI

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
