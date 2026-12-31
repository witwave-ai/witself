import SwiftUI

/// The measures of the Now screen for one window size.
///
/// One rule picks the arrangement: two columns (dial left, cards right) when
/// the window is at least 700 points wide or wider than it is tall, otherwise
/// one scrolling column. A window under 640 points wide cannot hold the two
/// side by side and keeps one column. The concept is drawn on a 390-point
/// screen with a 350-point card column; `unit` scales that column to the
/// room there is.
struct NowLayout: Equatable {
    /// Two columns rather than one.
    let isWide: Bool
    /// Scale of the card column: its type, paddings and radii.
    let unit: CGFloat
    /// Scale of the dial; 1 is the concept's 140-point outer ring.
    let dialScale: CGFloat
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
    let topPadding: CGFloat
    let bottomPadding: CGFloat

    /// - Parameters:
    ///   - size: the window inside its safe area.
    ///   - safeAreaTop: the height of the safe area above it.
    init(size: CGSize, safeAreaTop: CGFloat) {
        let width = size.width
        let height = size.height
        // A window too narrow to hold two columns side by side keeps one,
        // whatever its shape.
        isWide = (width >= 700 || width > height) && width >= 640

        if isWide {
            let margin: CGFloat = width >= 900 ? 40 : (width >= 760 ? 32 : 24)
            contentWidth = min(width - 2 * margin, 1040)
            rightWidth = min(max(contentWidth * 0.47, 320), 430)
            columnGap = min(max(contentWidth * 0.04, 20), 44)
            leftWidth = contentWidth - rightWidth - columnGap
            unit = min(max(rightWidth / 350, 0.9), 1.2)
            headerSpans = height >= 560
            leadMax = height * 0.16
            topPadding = headerSpans ? 16 : 12
            bottomPadding = headerSpans ? 16 : 4
            titleScale = min(max(leftWidth / 330, 0.9), 1.25)
            let header = headerSpans ? 28 * unit + 20 : 0
            let room = height - topPadding - bottomPadding - header - 78 * titleScale
            dialScale = min(max(min(leftWidth / 322, room / 318), 0.72), 1.5)
        } else {
            unit = min(max(min(width / 390, (width - 16) / 350), 0.75), 1.2)
            contentWidth = 350 * unit
            leftWidth = contentWidth
            rightWidth = contentWidth
            columnGap = 0
            headerSpans = true
            leadMax = 0
            dialScale = unit
            titleScale = unit
            // The concept starts its brand row 60 points down a 390-point screen.
            // Where the safe area already reaches that far, the row starts at its edge.
            topPadding = min(max(60 * unit - safeAreaTop, 0), 14)
            bottomPadding = 6
        }
    }
}
