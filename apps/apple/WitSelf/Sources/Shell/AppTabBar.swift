import SwiftUI

/// The floating bar that switches between the screens: a pill along the
/// bottom, or a rail on the leading side (see `ShellLayout`).
struct AppTabBar: View {
    let tabs: [AppTab]
    @Binding var selection: AppTab
    let layout: ShellLayout
    /// Whether the change of screen is animated.
    let animates: Bool

    var body: some View {
        let scale = layout.scale
        let stack = layout.placement == .bottom
            ? AnyLayout(HStackLayout(spacing: 4 * scale))
            : AnyLayout(VStackLayout(spacing: 4 * scale))
        stack {
            ForEach(Array(tabs.enumerated()), id: \.element) { place, tab in
                Button {
                    withAnimation(animates ? .easeInOut(duration: 0.2) : nil) {
                        selection = tab
                    }
                } label: {
                    item(tab, scale: scale)
                }
                .buttonStyle(.plain)
                .keyboardShortcut(KeyEquivalent(Character("\(place + 1)")), modifiers: .command)
                .accessibilityLabel(tab.title)
                .accessibilityAddTraits(tab == selection ? .isSelected : [])
                .accessibilityIdentifier("tab.\(tab.key)")
                // The labels keep their size, as a tab bar's do: someone who
                // reads large text gets them enlarged on a long press.
                .accessibilityShowsLargeContentViewer {
                    Label(tab.title, systemImage: tab.symbol)
                }
            }
        }
        // 6 + 50 + 6: `ShellLayout.barThickness`.
        .padding(6 * scale)
        .background {
            ground(scale: scale)
        }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isTabBar)
        .accessibilityIdentifier("tab.bar")
    }

    private func item(_ tab: AppTab, scale: CGFloat) -> some View {
        let isSelected = tab == selection
        return VStack(spacing: 2 * scale) {
            Image(systemName: tab.symbol)
                .font(.system(size: 18 * scale, weight: .semibold))
                .frame(height: 24 * scale)
                .accessibilityHidden(true)
            Text(tab.title)
                .font(.system(size: 10.5 * scale, weight: .semibold))
                .lineLimit(1)
        }
        .foregroundStyle(isSelected ? Theme.mint : Theme.tabIdle)
        .frame(width: layout.itemWidth(among: tabs.count), height: 50 * scale)
        .background(
            Theme.mint.opacity(isSelected ? 0.12 : 0),
            // On the rail an item is a square: with a smaller radius its
            // corners still hold the longest title.
            in: RoundedRectangle(
                cornerRadius: (layout.placement == .bottom ? 25 : 16) * scale,
                style: .continuous
            )
        )
        .contentShape(Rectangle())
    }

    /// The glass the bar is made of: what lies behind shows through, blurred
    /// and darkened, inside a hairline edge with a brighter top rim.
    private func ground(scale: CGFloat) -> some View {
        let shape = RoundedRectangle(cornerRadius: 31 * scale, style: .continuous)
        return shape
            .fill(.ultraThinMaterial)
            .overlay {
                shape.fill(Theme.barGround.opacity(0.6))
            }
            .overlay {
                shape.strokeBorder(.white.opacity(0.10), lineWidth: 1)
            }
            .overlay {
                shape.strokeBorder(.white.opacity(0.14), lineWidth: 1)
                    .mask(alignment: .top) {
                        LinearGradient(colors: [.white, .white.opacity(0)], startPoint: .top, endPoint: .bottom)
                            .frame(height: 31 * scale)
                    }
            }
            .shadow(color: .black.opacity(0.5), radius: 17 * scale, y: 14 * scale)
    }
}
