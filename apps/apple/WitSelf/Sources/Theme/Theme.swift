import SwiftUI

/// Type, surfaces and measures of the WitSelf look, from the approved concept
/// (concept 1). The look is dark only for now.
///
/// The colours are in `ThemeColors.swift`. WitSelf HQ compiles this file
/// too and brings colours of its own.
enum Theme {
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
