import SwiftUI

/// Colours, type and surfaces of the WitSelf look, from the approved concept
/// (concept 1). The app is dark only for now.
enum Theme {
    static let background = Color(hex: 0x07110E)
    static let ink = Color(hex: 0xEEF6F3)
    static let softInk = Color(hex: 0xE3EEEA)
    /// Labels inside a card.
    static let label = Color(hex: 0xC9D8D3)
    static let mute = Color(hex: 0x8EA39C)
    static let faint = Color(hex: 0x5C6F68)
    static let mint = Color(hex: 0x8CF1D2)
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

    /// The corner radius of every card, at unit 1.
    static let cardRadius: CGFloat = 24
    /// The room between a card's edge and its content: at the sides, and
    /// above its title.
    static let cardInset: CGFloat = 16
    static let cardTop: CGFloat = 14
}

extension Color {
    /// An sRGB colour from `0xRRGGBB`.
    init(hex: UInt32, opacity: Double = 1) {
        self.init(
            .sRGB,
            red: Double((hex >> 16) & 0xFF) / 255,
            green: Double((hex >> 8) & 0xFF) / 255,
            blue: Double(hex & 0xFF) / 255,
            opacity: opacity
        )
    }
}

extension View {
    /// The system font at a concept size. `unit` is the layout scale of the
    /// column the text sits in; Dynamic Type scales the result further,
    /// following `style`.
    func conceptFont(
        _ size: CGFloat,
        weight: Font.Weight = .regular,
        design: Font.Design = .default,
        unit: CGFloat = 1,
        relativeTo style: Font.TextStyle = .body
    ) -> some View {
        modifier(ConceptFont(size: size * unit, weight: weight, design: design, style: style))
    }

    /// The translucent card of the concept: a faint top-lit white wash with a
    /// hairline edge and a brighter top rim.
    func glassCard(cornerRadius: CGFloat) -> some View {
        modifier(GlassCard(cornerRadius: cornerRadius))
    }
}

private struct ConceptFont: ViewModifier {
    @ScaledMetric private var size: CGFloat
    private let weight: Font.Weight
    private let design: Font.Design

    init(size: CGFloat, weight: Font.Weight, design: Font.Design, style: Font.TextStyle) {
        _size = ScaledMetric(wrappedValue: size, relativeTo: style)
        self.weight = weight
        self.design = design
    }

    func body(content: Content) -> some View {
        content.font(.system(size: size, weight: weight, design: design))
    }
}

private struct GlassCard: ViewModifier {
    let cornerRadius: CGFloat

    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
        content
            .background {
                shape.fill(
                    LinearGradient(
                        colors: [.white.opacity(0.085), .white.opacity(0.04)],
                        startPoint: .top,
                        endPoint: .bottom
                    )
                )
            }
            .overlay {
                shape.strokeBorder(.white.opacity(0.09), lineWidth: 1)
            }
            .overlay {
                // The brighter rim along the top edge, fading out round the corners.
                shape.strokeBorder(.white.opacity(0.13), lineWidth: 1)
                    .mask(alignment: .top) {
                        LinearGradient(colors: [.white, .white.opacity(0)], startPoint: .top, endPoint: .bottom)
                            .frame(height: cornerRadius)
                    }
            }
    }
}
