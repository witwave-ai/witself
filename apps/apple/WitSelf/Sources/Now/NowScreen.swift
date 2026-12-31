import SwiftUI

/// The Now screen: one agent at a time, its last 24 hours as a dial around
/// its own picture, the seven counts of those hours, and the same hours in
/// its own words.
/// Everything shown is built-in sample data.
struct NowScreen: View {
    @State private var model = NowModel()
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.scenePhase) private var scenePhase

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
                    Group {
                        if layout.isWide {
                            columns(layout)
                        } else {
                            column(layout)
                        }
                    }
                    // A fresh sample day is put up as a launch would show
                    // it: nothing rolls or flashes over from the old one.
                    .id(model.dayNumber)
                    .frame(maxWidth: .infinity)
                    .frame(minHeight: window.size.height)
                }
                .scrollBounceBehavior(.basedOnSize)
                .scrollIndicators(.hidden)
                .scrollClipDisabled()
                statusBarShade(height: window.safeAreaInsets.top)
            }
        }
        // Larger text than this would crowd the dial off a phone screen.
        .dynamicTypeSize(...DynamicTypeSize.accessibility1)
        .task(id: model.dayNumber) {
            await model.run()
        }
        .onChange(of: scenePhase) { previous, phase in
            if phase == .background {
                model.didEnterBackground(at: .now)
            } else if previous == .background {
                model.willEnterForeground(at: .now)
            }
        }
    }

    // MARK: Arrangements

    /// One column, as drawn in the concept. The height its tab bar took is
    /// shared out: a little above the dial, a little above the counts, and
    /// the rest above the footer. In a window with room to spare the footer
    /// stays close to the card and the column sits in the middle.
    private func column(_ layout: NowLayout) -> some View {
        let unit = layout.unit
        return VStack(spacing: 0) {
            brandRow(unit)
                .padding(.horizontal, 2 * unit)
            switcher(unit)
                .padding(.top, 12 * unit)
            Spacer(minLength: 0)
                .frame(maxHeight: 18 * unit)
            dial(layout.dialScale)
                .zIndex(-2)
            headline(layout.titleScale)
                .padding(.top, 5 * unit)
            Spacer(minLength: 0)
                .frame(maxHeight: 12 * unit)
            counts(unit)
                .padding(.top, 9 * unit)
            ownWords(unit)
                .padding(.top, 9 * unit)
                .zIndex(-1)
            footerGap(layout)
            VersionLabel(unit: unit)
        }
        .frame(width: layout.contentWidth)
        .padding(.top, layout.topPadding)
        .padding(.bottom, layout.bottomPadding)
    }

    /// The room between the card and the version line.
    @ViewBuilder private func footerGap(_ layout: NowLayout) -> some View {
        if let most = layout.footerGapMax {
            Spacer(minLength: 14 * layout.unit)
                .frame(maxHeight: most)
        } else {
            Spacer(minLength: 14 * layout.unit)
        }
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
                    dial(layout.dialScale)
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
                    VersionLabel(unit: unit)
                        .padding(.top, 12 * unit)
                }
                .frame(width: layout.rightWidth)
            }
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

    /// Keeps scrolled content from showing through the status bar.
    private func statusBarShade(height: CGFloat) -> some View {
        LinearGradient(
            stops: [
                .init(color: Theme.background, location: 0),
                .init(color: Theme.background, location: 0.7),
                .init(color: Theme.background.opacity(0), location: 1),
            ],
            startPoint: .top,
            endPoint: .bottom
        )
        .frame(height: height)
        .offset(y: -height)
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

#Preview("Now") {
    NowScreen()
        .preferredColorScheme(.dark)
}
