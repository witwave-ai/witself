import SwiftUI
import UIKit

/// Where the data on screen lives. In this build that is the device itself:
/// the data is a built-in sample, and the app connects to nothing.
struct DataHomeCard: View {
    let unit: CGFloat

    /// What to call the device, and its symbol. An iPad app on a Mac says
    /// it runs on an iPad: ask for the Mac first.
    private static var device: (name: String, symbol: String) {
        if ProcessInfo.processInfo.isiOSAppOnMac {
            return ("Mac", "laptopcomputer")
        }
        return UIDevice.current.userInterfaceIdiom == .pad ? ("iPad", "ipad") : ("iPhone", "iphone")
    }

    var body: some View {
        let device = Self.device
        VStack(alignment: .leading, spacing: 0) {
            CardTitle(title: "Where this sample lives", unit: unit)
            VStack(alignment: .leading, spacing: 0) {
                HStack(spacing: 12 * unit) {
                    CardIcon(symbol: device.symbol, unit: unit)
                    VStack(alignment: .leading, spacing: 5 * unit) {
                        Text("On this \(device.name)")
                            .conceptFont(18, weight: .semibold, unit: unit, relativeTo: .headline)
                            .foregroundStyle(Theme.ink)
                        Text("SAMPLE DATA")
                            .conceptFont(9.5, weight: .semibold, design: .monospaced, unit: unit, relativeTo: .caption2)
                            .tracking(0.95 * unit)
                            .foregroundStyle(Theme.mint)
                            .padding(.horizontal, 7 * unit)
                            .padding(.vertical, 3 * unit)
                            .background(Theme.mint.opacity(0.12), in: Capsule())
                            .accessibilityLabel("Sample data")
                    }
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
                }
                HStack(spacing: 8 * unit) {
                    LiveDot(size: 7 * unit)
                        .accessibilityHidden(true)
                    Text("Built in, and works offline")
                        .conceptFont(13.5, weight: .medium, unit: unit, relativeTo: .footnote)
                        .foregroundStyle(Theme.ink)
                }
                .padding(.top, 13 * unit)
                Text("No account is connected yet. The app sends nothing.")
                    .conceptFont(12.5, unit: unit, relativeTo: .footnote)
                    .foregroundStyle(Theme.mute)
                    .padding(.top, 4 * unit)
            }
            .padding(.top, CardTitle.gap * unit)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("account.dataHome")
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, Theme.cardInset * unit)
        .padding(.vertical, Theme.cardTop * unit)
        .card(unit: unit)
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}

/// The square tile with a symbol that leads a card's main line.
struct CardIcon: View {
    let symbol: String
    let unit: CGFloat

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 12 * unit, style: .continuous)
        Image(systemName: symbol)
            .font(.system(size: 20 * unit, weight: .medium))
            .foregroundStyle(Theme.mint)
            .frame(width: 46 * unit, height: 46 * unit)
            .background(Theme.mint.opacity(0.12), in: shape)
            .overlay {
                shape.strokeBorder(Theme.mint.opacity(0.3), lineWidth: 1)
            }
            .accessibilityHidden(true)
    }
}
