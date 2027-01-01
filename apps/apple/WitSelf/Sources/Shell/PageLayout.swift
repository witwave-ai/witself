import SwiftUI

/// The measures of a screen of cards, such as Usage and Account, for the
/// room the tab bar leaves it.
///
/// As on the Now screen, a room wider than it is tall and at least 590
/// points wide gets two columns under one header. Any other gets the
/// concept's one column, which scrolls where the screen is short.
struct PageLayout: Equatable {
    /// Two columns rather than one.
    let isWide: Bool
    /// Scale of the cards: their type, paddings and radii.
    let unit: CGFloat
    /// Width of everything together.
    let contentWidth: CGFloat
    /// Width of one column.
    let columnWidth: CGFloat
    let columnGap: CGFloat
    /// The content starts at the top of the window, as on a phone. In a
    /// window with room to spare it sits in the middle.
    let startsAtTop: Bool
    /// Whether the faint dot grid is drawn: where there is room around the
    /// content.
    let showsGrid: Bool
    let topPadding: CGFloat
    let bottomPadding: CGFloat

    /// - Parameters:
    ///   - size: the window inside its safe area, which keeps the tab
    ///     bar's room clear.
    ///   - safeAreaTop: the height of the safe area above it.
    ///   - columnHeight: the height of the screen's one column at unit 1.
    ///   - wideHeight: the height of its two columns under their header at
    ///     unit 1.
    init(size: CGSize, safeAreaTop: CGFloat, columnHeight: CGFloat, wideHeight: CGFloat) {
        let width = size.width
        let height = size.height
        isWide = ScreenMetrics.isWide(size)

        if isWide {
            let margin: CGFloat = width >= 900 ? 40 : (width >= 760 ? 32 : 24)
            contentWidth = min(width - 2 * margin, 1040)
            columnGap = min(max(contentWidth * 0.04, 20), 44)
            columnWidth = (contentWidth - columnGap) / 2
            startsAtTop = height < 560
            topPadding = startsAtTop ? 12 : 16
            bottomPadding = startsAtTop ? 8 : 16
            // As large as a column's width and the window's height allow.
            let heightUnit = (height - topPadding - bottomPadding) / wideHeight
            unit = min(max(min(columnWidth / 350, heightUnit), 0.85), 1.5)
            showsGrid = true
        } else {
            if width >= ScreenMetrics.phoneWidth {
                topPadding = 16
                bottomPadding = 16
                unit = ScreenMetrics.roomyUnit(size: size, padding: 16, columnHeight: columnHeight)
                startsAtTop = false
                showsGrid = true
            } else {
                unit = ScreenMetrics.phoneUnit(width)
                // The concept starts its title 58 points down a 390-point
                // screen. Where the safe area reaches further, the title
                // keeps a little clear of it.
                topPadding = min(max(58 * unit - safeAreaTop, 4), 14)
                bottomPadding = 10
                startsAtTop = true
                showsGrid = false
            }
            contentWidth = 350 * unit
            columnWidth = contentWidth
            columnGap = 0
        }
    }
}
