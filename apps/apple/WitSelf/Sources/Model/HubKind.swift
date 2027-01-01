import SwiftUI

/// The two kinds of hub an account can live in. A hub is everything that
/// runs an account: a server, a worker and a database. Witself's own code
/// and documents call it a cell; the app never does.
enum HubKind: String, CaseIterable, Sendable {
    /// On a computer of one's own.
    case local
    /// Run by Witself. Other accounts live in it too, so it shows its
    /// health and this account's part, and nothing of the whole.
    case managed

    var title: String {
        switch self {
        case .local: "Local hub"
        case .managed: "Managed hub"
        }
    }

    /// The name of the SF Symbol for what the hub runs on.
    var symbol: String {
        switch self {
        case .local: "desktopcomputer"
        case .managed: "cloud.fill"
        }
    }

    var color: Color {
        switch self {
        case .local: Theme.mint
        case .managed: Theme.sky
        }
    }
}
