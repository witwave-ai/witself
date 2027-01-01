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
            Text("WHERE YOUR DATA LIVES")
                .cardLabel(unit: unit)
                .accessibilityLabel("Where your data lives")
                .accessibilityAddTraits(.isHeader)
                .lineLimit(1)
                .minimumScaleFactor(0.7)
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
            .padding(.top, 11 * unit)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("account.dataHome")
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 18 * unit)
        .padding(.vertical, 15 * unit)
        .glassCard(cornerRadius: 26 * unit)
        .overlay {
            // The concept's bright edge, for the card a screen leads with.
            RoundedRectangle(cornerRadius: 26 * unit, style: .continuous)
                .strokeBorder(
                    LinearGradient(
                        colors: [Theme.mint, Theme.violet.opacity(0.75), Theme.blue.opacity(0.8)],
                        startPoint: .topLeading,
                        endPoint: .bottomTrailing
                    ),
                    lineWidth: 1.25
                )
        }
        .background {
            RoundedRectangle(cornerRadius: 26 * unit, style: .continuous)
                .fill(Theme.mint.opacity(0.10))
                .blur(radius: 26 * unit)
                .accessibilityHidden(true)
        }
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
