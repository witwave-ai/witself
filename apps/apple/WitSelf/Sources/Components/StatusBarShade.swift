import SwiftUI

/// Keeps scrolled content from showing through the status bar. It goes at
/// the top of a screen, over its scroll view.
struct StatusBarShade: View {
    /// The height of the safe area above the screen.
    let height: CGFloat

    var body: some View {
        LinearGradient(
            stops: [
                .init(color: Theme.background, location: 0),
                .init(color: Theme.background, location: 0.7),
                .init(color: Theme.background.opacity(0), location: 1),
            ],
            startPoint: .top,
            endPoint: .bottom
        )
        .frame(height: height)
        .offset(y: -height)
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}
