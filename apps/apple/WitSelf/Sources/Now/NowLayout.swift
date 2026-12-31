import SwiftUI

/// The measures of the Now screen for one window size.
///
/// One rule picks the arrangement: two columns (dial left, cards right) when
/// the window is wider than it is tall and at least 640 points wide,
/// otherwise one column, as drawn in the concept.
///
/// The concept is drawn on a 390-point screen with a 350-point card column;
/// `unit` scales that column to the room there is. On a phone the width sets
/// the unit, up to 1.2, and the column scrolls where the screen is short. A
/// one-column window at least 700 points wide, such as a tablet held
/// upright, is scaled further, up to 1.6, as far as its width and its height
/// allow, so that the column fills the height without scrolling.
struct NowLayout: Equatable {
    /// The height of the one column at unit 1 with its gaps open.
    private static let columnHeight: CGFloat = 750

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
    /// One column only: the most room between the card and the version line.
    /// On a phone (`nil`) that gap takes what the screen has left over; in a
    /// larger window it stays small and the column sits in the middle.
    let footerGapMax: CGFloat?
    /// Whether the faint dot grid is drawn: where there is room around the
    /// content.
    let showsGrid: Bool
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
        isWide = width > height && width >= 640

        if isWide {
            let margin: CGFloat = width >= 900 ? 40 : (width >= 760 ? 32 : 24)
            contentWidth = min(width - 2 * margin, 1040)
            rightWidth = min(max(contentWidth * 0.47, 320), 430)
            columnGap = min(max(contentWidth * 0.04, 20), 44)
            leftWidth = contentWidth - rightWidth - columnGap
            unit = min(max(rightWidth / 350, 0.9), 1.2)
            headerSpans = height >= 560
            leadMax = height * 0.16
            footerGapMax = nil
            showsGrid = true
            topPadding = headerSpans ? 16 : 12
            bottomPadding = headerSpans ? 16 : 4
            titleScale = min(max(leftWidth / 330, 0.9), 1.25)
            let header = headerSpans ? 28 * unit + 20 : 0
            let room = height - topPadding - bottomPadding - header - 78 * titleScale
            dialScale = min(max(min(leftWidth / 322, room / 318), 0.72), 1.5)
        } else {
            // The concept's column, as large as the width allows.
            let widthUnit = min(width / 390, (width - 16) / 350)
            if width >= 700 {
                // Room to spare: as large as the height allows as well.
                topPadding = 16
                bottomPadding = 16
                let heightUnit = (height - topPadding - bottomPadding) / Self.columnHeight
                unit = min(max(min(widthUnit, heightUnit), 1.2), 1.6)
                footerGapMax = 18 * unit
                showsGrid = true
            } else {
                unit = min(max(widthUnit, 0.75), 1.2)
                // The concept starts its brand row 60 points down a 390-point screen.
                // Where the safe area already reaches that far, the row starts at its edge.
                topPadding = min(max(60 * unit - safeAreaTop, 0), 14)
                bottomPadding = 6
                footerGapMax = nil
                showsGrid = false
            }
            contentWidth = 350 * unit
            leftWidth = contentWidth
            rightWidth = contentWidth
            columnGap = 0
            headerSpans = true
            leadMax = 0
            dialScale = unit
            titleScale = unit
        }
    }
}
