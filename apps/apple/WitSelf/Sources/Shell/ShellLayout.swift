import SwiftUI

/// Where the tab bar sits in a window, and the room the screens leave it.
///
/// It floats along the bottom, as drawn in the concept. A window that is
/// wider than it is tall and short, such as a phone held sideways, has no
/// height to spare: there the bar is a rail on the leading side.
struct ShellLayout: Equatable {
    enum Placement {
        case bottom, leading
    }

    /// The bar's thickness at scale 1: the height of the pill, the width of
    /// the rail.
    static let barThickness: CGFloat = 62

    let placement: Placement
    /// Scale of the bar; 1 is the concept's 62-point pill.
    let scale: CGFloat
    /// The room the screens keep clear along the bar's edge, measured
    /// inside the safe area.
    let reserve: CGFloat
    /// How far the bar reaches out of the safe area towards the edge of the
    /// screen. On a phone with a home indicator the pill stands partly in
    /// the margin kept for it, as drawn; a negative value keeps the bar
    /// that far inside the safe area.
    let overhang: CGFloat
    /// The width of the window inside its safe area.
    private let windowWidth: CGFloat

    /// - Parameters:
    ///   - size: the window inside its safe area.
    ///   - safeArea: the safe area around it.
    init(size: CGSize, safeArea: EdgeInsets) {
        windowWidth = size.width
        if size.width > size.height, size.height < 560 {
            placement = .leading
            scale = 1
            overhang = 0
            reserve = Self.barThickness + 8
        } else {
            placement = .bottom
            scale = min(max(min(size.width, size.height) / 390, 1), 1.15)
            // The concept's pill ends 22 points above the edge of a screen
            // whose home indicator keeps 34 clear: 12 points into that
            // margin. Where the margin is smaller, the pill keeps 10 points
            // from the edge of the screen.
            let fromScreenEdge = max(safeArea.bottom - 12 * scale, 10)
            overhang = safeArea.bottom - fromScreenEdge
            reserve = max(Self.barThickness * scale - overhang + 6 * scale, 0)
        }
    }

    /// The width of one of `count` items: the concept's 76 points, or less
    /// where the window is too narrow for all of them.
    func itemWidth(among count: Int) -> CGFloat {
        guard placement == .bottom else { return 50 * scale }
        let gaps = 4 * scale * CGFloat(count - 1) + 12 * scale
        return min(76 * scale, (windowWidth - 2 * 10 - gaps) / CGFloat(max(count, 1)))
    }

    /// The edge the bar stands on.
    var edge: Edge.Set {
        placement == .bottom ? .bottom : .leading
    }

    var alignment: Alignment {
        placement == .bottom ? .bottom : .leading
    }

    /// The bar's offset from its place on the safe area's edge.
    var offset: CGSize {
        placement == .bottom ? CGSize(width: 0, height: overhang) : .zero
    }
}
