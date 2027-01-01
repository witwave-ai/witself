import SwiftUI

/// The measures of the Now screen for the room the tab bar leaves it.
///
/// One rule picks the arrangement: two columns (dial left, cards right) when
/// that room is wider than it is tall and at least 590 points wide,
/// otherwise one column, as drawn in the concept.
///
/// `unit` scales the concept's column to the room there is (see
/// `ScreenMetrics`). The window's size settles everything here except the
/// dial. The dial takes the height the other parts leave it, between
/// `dialFloor` and `dialScale`: how tall those parts are depends on the text
/// size the person has chosen, and no estimate made here would hold for
/// every one. Only when the dial at its floor still does not fit does the
/// screen scroll.
struct NowLayout: Equatable {
    /// The height of the one column at unit 1 with its gaps open.
    private static let columnHeight: CGFloat = 719

    /// Two columns rather than one.
    let isWide: Bool
    /// Scale of the card column: its type, paddings and radii.
    let unit: CGFloat
    /// Scale of the dial where it has the room; 1 is the concept's
    /// 140-point outer ring.
    let dialScale: CGFloat
    /// The smallest scale the dial is drawn at.
    let dialFloor: CGFloat
    /// Scale of the name and status lines under the dial.
    let titleScale: CGFloat
    /// Width of everything together.
    let contentWidth: CGFloat
    let leftWidth: CGFloat
    let rightWidth: CGFloat
    let columnGap: CGFloat
    /// Wide only: the brand row runs across both columns rather than
    /// heading the right one.
    let headerSpans: Bool
    /// Wide only: the most room left above the two columns. In a tall window
    /// they sit above the middle rather than on it.
    let leadMax: CGFloat
    /// One column only: the column starts at the top of the window, as on a
    /// phone. In a larger window it sits in the middle.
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
    init(size: CGSize, safeAreaTop: CGFloat) {
        let width = size.width
        let height = size.height
        isWide = ScreenMetrics.isWide(size)

        if isWide {
            let margin: CGFloat = width >= 900 ? 40 : (width >= 760 ? 32 : 24)
            contentWidth = min(width - 2 * margin, 1040)
            rightWidth = min(max(contentWidth * 0.47, 320), 430)
            columnGap = min(max(contentWidth * 0.04, 20), 44)
            leftWidth = contentWidth - rightWidth - columnGap
            unit = min(max(rightWidth / 350, 0.9), 1.2)
            headerSpans = height >= 560
            leadMax = height * 0.16
            startsAtTop = true
            showsGrid = true
            topPadding = headerSpans ? 16 : 12
            bottomPadding = headerSpans ? 16 : 4
            titleScale = min(max(leftWidth / 330, 0.9), 1.25)
            // The dial is never wider than its column: the narrowest one,
            // a small phone's held sideways, holds less than 0.72 of it.
            dialFloor = min(0.72, leftWidth / DialGeometry(scale: 1).boxSide)
            dialScale = min(max(leftWidth / 322, dialFloor), 1.5)
        } else {
            if width >= ScreenMetrics.phoneWidth {
                topPadding = 16
                bottomPadding = 16
                unit = ScreenMetrics.roomyUnit(size: size, padding: 16, columnHeight: Self.columnHeight)
                startsAtTop = false
                showsGrid = true
            } else {
                unit = ScreenMetrics.phoneUnit(width)
                // The concept starts its brand row 60 points down a 390-point screen.
                // Where the safe area already reaches that far, the row starts at its edge.
                topPadding = min(max(60 * unit - safeAreaTop, 0), 14)
                bottomPadding = 4
                startsAtTop = true
                showsGrid = false
            }
            contentWidth = 350 * unit
            leftWidth = contentWidth
            rightWidth = contentWidth
            columnGap = 0
            headerSpans = true
            leadMax = 0
            dialScale = unit
            dialFloor = 0.72 * unit
            titleScale = unit
        }
    }
}
