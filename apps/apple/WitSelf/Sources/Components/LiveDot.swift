import SwiftUI

/// The small glowing dot that marks something live. With `pulses` its glow
/// breathes softly; without, it rests at the concept's value.
struct LiveDot: View {
    var color: Color = Theme.accent
    var size: CGFloat = 7
    var glows = true
    var pulses = false

    var body: some View {
        if glows, pulses {
            Circle()
                .fill(color)
                .frame(width: size, height: size)
                .phaseAnimator([false, true]) { dot, bright in
                    dot.shadow(color: color.opacity(bright ? 1 : 0.25), radius: size * (bright ? 0.95 : 0.5))
                } animation: { _ in
                    .easeInOut(duration: 1.5)
                }
        } else {
            Circle()
                .fill(color)
                .frame(width: size, height: size)
                .shadow(color: glows ? color : .clear, radius: size * 5 / 7)
        }
    }
}
