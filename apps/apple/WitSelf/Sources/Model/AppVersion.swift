import Foundation

/// The app's version and build number, read from the bundle.
enum AppVersion {
    /// "Version X (N)". The UI tests look for exactly this format: keep it.
    static var text: String? {
        guard let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String,
              let build = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String else { return nil }
        return "Version \(version) (\(build))"
    }
}
