import SwiftUI

/// The colours of the WitSelf app.
extension Theme {
    static let background = Color(hex: 0x07110E)
    static let ink = Color(hex: 0xEEF6F3)
    static let softInk = Color(hex: 0xE3EEEA)
    /// Labels inside a card.
    static let label = Color(hex: 0xC9D8D3)
    static let mute = Color(hex: 0x8EA39C)
    static let faint = Color(hex: 0x5C6F68)
    static let mint = Color(hex: 0x8CF1D2)
    /// The colour of the app itself: titles, what is live, what is selected.
    static let accent = mint
    static let idle = Color(hex: 0x48564F)
    static let violet = Color(hex: 0xBD9AFF)
    static let violetInk = Color(hex: 0xCDB6FF)
    static let cyan = Color(hex: 0x55CFDF)
    static let blue = Color(hex: 0x72A8FF)
    /// What Witself runs, where mint is what runs at home.
    static let sky = Color(hex: 0x9CC4FF)
    /// A tab that is not the selected one.
    static let tabIdle = Color(hex: 0x7F928B)
    /// The tint of the tab bar's glass.
    static let barGround = Color(hex: 0x14201C)
}
