import Foundation

/// The last good file from GitHub, kept on the device, so that the app opens
/// with the newest numbers it has seen, also without a connection.
///
/// Every number in it is public. It lies with the caches: the system may
/// remove it, and the app then opens with the numbers it was built with.
struct SavedFile: Codable, Sendable {
    let file: Data
    let tag: String?

    private static var place: URL {
        URL.cachesDirectory.appending(path: "progress-feed.json")
    }

    static func read() -> SavedFile? {
        guard let data = try? Data(contentsOf: place) else { return nil }
        return try? JSONDecoder().decode(SavedFile.self, from: data)
    }

    /// A file that cannot be kept is only asked for again at the next launch.
    func write() async {
        guard let data = try? JSONEncoder().encode(self) else { return }
        try? data.write(to: Self.place, options: .atomic)
    }
}
