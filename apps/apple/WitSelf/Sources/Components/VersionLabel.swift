import SwiftUI

/// "Version X (N)", read from the bundle. The UI tests look for exactly this
/// format: keep it.
struct VersionLabel: View {
    var unit: CGFloat = 1

    var body: some View {
        if let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String,
           let build = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String {
            Text("Version \(version) (\(build))")
                .conceptFont(10.5, design: .monospaced, unit: unit, relativeTo: .caption2)
                .foregroundStyle(Theme.faint)
                .multilineTextAlignment(.center)
        }
    }
}
