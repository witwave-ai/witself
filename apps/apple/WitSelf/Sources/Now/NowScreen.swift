import SwiftUI

/// The Now screen: one agent at a time, its last 24 hours as a dial around
/// its own picture, the seven counts of those hours, and the same hours in
/// its own words.
/// Everything shown is built-in sample data.
struct NowScreen: View {
    let model: SampleModel
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    /// Whether anything may move by itself: off under Reduce Motion and when
    /// a launch argument asks for a still screen.
    private var moves: Bool {
        !reduceMotion && !model.options.isStill
    }

    var body: some View {
        GeometryReader { window in
            let layout = NowLayout(size: window.size, safeAreaTop: window.safeAreaInsets.top)
            ZStack(alignment: .top) {
                StageBackground(showsGrid: layout.showsGrid)
                ScrollView(.vertical) {
                    // The arrangement is offered the window's height and
                    // fits itself to it. It scrolls only when its parts do
                    // not fit at their smallest.
                    FittedPage(height: window.size.height, startsAtTop: layout.startsAtTop) {
                        Group {
                            if layout.isWide {
                                columns(layout)
                            } else {
                                column(layout)
                            }
                        }
                        // A fresh sample day is put up as a launch would
                        // show it: nothing rolls or flashes over from the
                        // old one.
                        .id(model.dayNumber)
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
                .scrollIndicators(.hidden)
                .scrollClipDisabled()
                StatusBarShade(height: window.safeAreaInsets.top)
            }
        }
        // Larger text than this would crowd the dial off a phone screen.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
    }

    // MARK: Arrangements

    /// One column, as drawn in the concept. The dial comes first for height:
    /// it is as large as the other parts allow. What is then left over opens
    /// a little room above the dial and above the counts.
    private func column(_ layout: NowLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            brandRow(unit)
                .padding(.horizontal, 2 * unit)
            switcher(unit)
                .padding(.top, 12 * unit)
            gap(18 * unit)
            fittedDial(layout)
                .zIndex(-2)
            headline(layout.titleScale)
                .padding(.top, 5 * unit)
            gap(12 * unit)
            counts(unit)
                .padding(.top, 9 * unit)
            ownWords(unit)
                .padding(.top, 9 * unit)
                .zIndex(-1)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    /// Room that opens, up to `most`, where the window has height to spare.
    private func gap(_ most: CGFloat) -> some View {
        Spacer(minLength: 0)
            .frame(maxHeight: most)
    }

    /// Two columns: the dial with the agent's name on the left, the cards on
    /// the right.
    private func columns(_ layout: NowLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            if layout.headerSpans {
                brandRow(unit)
                    .padding(.bottom, 20)
            }
            Spacer(minLength: 0)
                .frame(maxHeight: layout.leadMax)
            HStack(alignment: .center, spacing: layout.columnGap) {
                VStack(spacing: 0) {
                    fittedDial(layout)
                    headline(layout.titleScale)
                        .padding(.top, 5 * layout.titleScale)
                }
                .frame(width: layout.leftWidth)
                .zIndex(-2)
                VStack(spacing: 0) {
                    if !layout.headerSpans {
                        brandRow(unit)
                            .padding(.horizontal, 2 * unit)
                            .padding(.bottom, 14 * unit)
                    }
                    switcher(unit)
                    counts(unit)
                        .padding(.top, 16 * unit)
                    ownWords(unit)
                        .padding(.top, 9 * unit)
                        .zIndex(-1)
                }
                .frame(width: layout.rightWidth)
            }
            // The columns take their height before the room around them.
            .layoutPriority(1)
            Spacer(minLength: 0)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    // MARK: Parts

    // Each part keeps its own height. Text that may shrink to fit a narrow
    // width would otherwise be squeezed by the stack to make room for spacers.

    private func brandRow(_ unit: CGFloat) -> some View {
        BrandRow(liveCount: model.liveCount, unit: unit, pulses: moves)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func switcher(_ unit: CGFloat) -> some View {
        AgentSwitcher(agents: model.agents, selectedID: model.selectedID, unit: unit) { agent in
            withAnimation(reduceMotion ? nil : .easeInOut(duration: 0.28)) {
                model.selectedID = agent.id
            }
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    /// The dial at the size the arrangement has room for, between the
    /// layout's floor and its full scale. In a stack it is offered height
    /// before the parts beside it.
    private func fittedDial(_ layout: NowLayout) -> some View {
        let side = DialGeometry(scale: 1).boxSide
        return GeometryReader { room in
            dial(min(room.size.width, room.size.height) / side)
                .frame(width: room.size.width, height: room.size.height)
        }
        .frame(
            minHeight: side * layout.dialFloor,
            idealHeight: side * layout.dialFloor,
            maxHeight: side * layout.dialScale
        )
        .layoutPriority(1)
    }

    private func dial(_ scale: CGFloat) -> some View {
        let agent = model.selected
        return ActivityDial(
            agent: agent,
            day: model.day(for: agent),
            hour: model.hour,
            scale: scale,
            event: model.lastEvent,
            animates: moves
        )
        .id(agent.id)
        .transition(.opacity)
        .background {
            DialGlow()
                .frame(width: 530 * scale, height: 470 * scale)
                .offset(y: 17 * scale)
        }
    }

    private func headline(_ scale: CGFloat) -> some View {
        let agent = model.selected
        let hoursBack = model.day(for: agent).hoursSinceLastEntry(from: model.currentHour)
        return AgentHeadline(
            agent: agent,
            session: model.session(for: agent),
            hoursSinceLastEntry: hoursBack,
            scale: scale,
            counts: !model.options.isStill,
            pulses: moves
        )
        .fixedSize(horizontal: false, vertical: true)
    }

    private func counts(_ unit: CGFloat) -> some View {
        CountsStrip(
            counts: model.day(for: model.selected).totalCounts,
            unit: unit,
            rolls: !reduceMotion
        )
        .fixedSize(horizontal: false, vertical: true)
    }

    private func ownWords(_ unit: CGFloat) -> some View {
        let agent = model.selected
        let memories = model.day(for: agent).totalCounts[ActivityKind.memories.rawValue]
        // The notes come from memories. When the oldest hours leave the
        // window, the oldest notes leave with them.
        return OwnWordsCard(agent: agent, notes: Array(agent.notes.suffix(memories)), unit: unit)
            .fixedSize(horizontal: false, vertical: true)
            .background(alignment: .bottomTrailing) {
                CardGlow()
                    .frame(width: 380 * unit, height: 380 * unit)
                    .offset(x: 160 * unit, y: 152 * unit)
            }
    }
}

#Preview("Now") {
    NowScreen(model: SampleModel())
        .preferredColorScheme(.dark)
}
