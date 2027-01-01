import SwiftUI

/// The small "SAMPLE" tag beside a screen's title: what the screen shows is
/// built-in sample data, not an account.
struct SampleTag: View {
    let unit: CGFloat

    var body: some View {
        Text("SAMPLE")
            .conceptFont(8.5, weight: .semibold, design: .monospaced, unit: unit, relativeTo: .caption2)
            .tracking(0.9 * unit)
            .foregroundStyle(Theme.mute)
            .lineLimit(1)
            .padding(.horizontal, 5 * unit)
            .padding(.vertical, 2.5 * unit)
            .overlay {
                RoundedRectangle(cornerRadius: 5 * unit, style: .continuous)
                    .strokeBorder(.white.opacity(0.16), lineWidth: 1)
            }
            .accessibilityLabel("Sample data")
    }
}
