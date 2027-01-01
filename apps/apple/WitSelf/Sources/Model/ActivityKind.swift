import SwiftUI

/// The seven kinds of agent activity, in the fixed order and colours of the
/// terminal view. They are shown side by side and never added into one total.
enum ActivityKind: Int, CaseIterable, Identifiable, Sendable {
    case operations, transcripts, facts, memories, secrets, email, messages

    var id: Int { rawValue }

    var title: String {
        switch self {
        case .operations: "Operations"
        case .transcripts: "Transcripts"
        case .facts: "Facts"
        case .memories: "Memories"
        case .secrets: "Secrets"
        case .email: "Email"
        case .messages: "Messages"
        }
    }

    /// The three-letter code under a count.
    var code: String {
        switch self {
        case .operations: "OPS"
        case .transcripts: "TRN"
        case .facts: "FCT"
        case .memories: "MEM"
        case .secrets: "SEC"
        case .email: "EML"
        case .messages: "MSG"
        }
    }

    var color: Color {
        switch self {
        case .operations: Color(hex: 0x72A8FF)
        case .transcripts: Color(hex: 0x55CFDF)
        case .facts: Color(hex: 0xB0BED0)
        case .memories: Color(hex: 0xBD9AFF)
        case .secrets: Color(hex: 0xEDBF67)
        case .email: Color(hex: 0x75D19C)
        case .messages: Color(hex: 0xF199C5)
        }
    }

    /// "412 operations", "1 fact", "3 email": for spoken summaries.
    func spoken(_ count: Int) -> String {
        let noun: String = switch self {
        case .operations: count == 1 ? "operation" : "operations"
        case .transcripts: count == 1 ? "transcript" : "transcripts"
        case .facts: count == 1 ? "fact" : "facts"
        case .memories: count == 1 ? "memory" : "memories"
        case .secrets: count == 1 ? "secret" : "secrets"
        case .email: "email"
        case .messages: count == 1 ? "message" : "messages"
        }
        return "\(count) \(noun)"
    }
}
