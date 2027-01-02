import SwiftUI

/// The measures of the Progress screen for a window.
///
/// One column of cards under a header, which scrolls where it is longer than
/// the window. On a phone held upright it is the WitSelf app's column; in any
/// wider window every card spans the window, and has more to say there.
struct ProgressLayout: Equatable {
    /// The narrowest window whose cards span it.
    private static let wideWidth: CGFloat = 480

    let isWide: Bool
    /// Scale of the cards: their type, paddings and radii.
    let unit: CGFloat
    let contentWidth: CGFloat
    let topPadding: CGFloat
    let bottomPadding: CGFloat = 16

    /// - Parameters:
    ///   - size: the window inside its safe area.
    ///   - safeAreaTop: the height of the safe area above it.
    init(size: CGSize, safeAreaTop: CGFloat) {
        let width = size.width
        isWide = width >= Self.wideWidth
        if isWide {
            let margin: CGFloat = width >= 900 ? 40 : (width >= 760 ? 32 : 20)
            contentWidth = min(width - 2 * margin, 1100)
            // A phone held sideways keeps a phone's type.
            unit = min(max(min(width, size.height) / 740, 1), 1.2)
            topPadding = size.height < 560 ? 12 : 16
        } else {
            unit = ScreenMetrics.phoneUnit(width)
            contentWidth = 350 * unit
            // The title starts where the WitSelf app's titles do.
            topPadding = min(max(58 * unit - safeAreaTop, 4), 14)
        }
    }

    /// The width of a card's content.
    var chartWidth: CGFloat { contentWidth - 2 * Theme.cardInset * unit }
}
