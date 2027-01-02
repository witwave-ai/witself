import SwiftUI

/// The colours of WitSelf HQ: amber where the WitSelf app is mint, on a
/// warm near-black, so that the two apps are never taken for each other.
extension Theme {
    static let background = Color(hex: 0x110D06)
    static let ink = Color(hex: 0xF8F3E8)
    static let softInk = Color(hex: 0xF0E8D8)
    /// Labels inside a card.
    static let label = Color(hex: 0xDCD2BE)
    static let mute = Color(hex: 0xA99D87)
    static let amber = Color(hex: 0xFFC24B)
    static let orange = Color(hex: 0xFF8A3D)
    /// The colour of the app itself: titles, what is live, what is selected.
    static let accent = amber
    /// A release, beside the amber of the work.
    static let sky = Color(hex: 0x9CC4FF)

    /// One hue from the cards' ground to amber, for an amount from none to
    /// most.
    static let ramp: [Color] = [0x2A2215, 0x54400F, 0x8C6614, 0xC8921F, 0xFFC24B].map { Color(hex: $0) }
    /// A bar that is not the one a chart leads with.
    static let bar = Color(hex: 0xA97A1B)
}
