import SwiftUI

/// The measures every screen shares.
///
/// The concept is drawn on a 390-point screen with a 350-point column of
/// cards. A screen scales that column to its window by one number, its unit.
enum ScreenMetrics {
    /// The widest a window can be and still be laid out as a phone.
    static let phoneWidth: CGFloat = 700

    /// The narrowest room that holds two columns side by side. A 4.7-inch
    /// phone held sideways has 597 points beside the tab bar.
    static let twoColumnWidth: CGFloat = 590

    /// Two columns rather than one: the room a screen has, beside or above
    /// the tab bar, is wider than it is tall and wide enough to hold them
    /// side by side.
    static func isWide(_ size: CGSize) -> Bool {
        size.width > size.height && size.width >= twoColumnWidth
    }

    /// The unit at which the concept's column takes up the whole width.
    static func widthUnit(_ width: CGFloat) -> CGFloat {
        min(width / 390, (width - 16) / 350)
    }

    /// The unit of a phone's one column. The width sets it, and it stops a
    /// little over the concept's own size: a larger phone gets more room
    /// around the column rather than larger type.
    static func phoneUnit(_ width: CGFloat) -> CGFloat {
        min(max(widthUnit(width), 0.75), 1.06)
    }

    /// The unit of one column in a window with room to spare, such as a
    /// tablet held upright: as large as its width and its height allow.
    /// - Parameter columnHeight: the height of the column at unit 1.
    static func roomyUnit(size: CGSize, padding: CGFloat, columnHeight: CGFloat) -> CGFloat {
        let heightUnit = (size.height - 2 * padding) / columnHeight
        return min(max(min(widthUnit(size.width), heightUnit), 1.2), 1.6)
    }
}
