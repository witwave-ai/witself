import SwiftUI

/// Lays a screen's content out in a scroll view so that it fits the window
/// where it can and scrolls where it cannot.
///
/// The content is offered the window's height. Content that can give way,
/// such as the Now screen's dial, fits itself to that. The page is taller
/// than the window, and scrolls, only when the content answers with more
/// than it was offered.
struct FittedPage: Layout {
    /// The height of the window the page scrolls in.
    var height: CGFloat
    /// Content shorter than the window starts at its top; otherwise it sits
    /// in the middle.
    var startsAtTop = true

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let content = subviews.first else { return .zero }
        let size = content.sizeThatFits(offer(width: proposal.width))
        return CGSize(width: proposal.width ?? size.width, height: max(size.height, height))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        guard let content = subviews.first else { return }
        let offer = offer(width: bounds.width)
        let spare = max(bounds.height - content.sizeThatFits(offer).height, 0)
        content.place(
            at: CGPoint(x: bounds.midX, y: bounds.minY + (startsAtTop ? 0 : spare / 2)),
            anchor: .top,
            proposal: offer
        )
    }

    private func offer(width: CGFloat?) -> ProposedViewSize {
        ProposedViewSize(width: width, height: height)
    }
}
