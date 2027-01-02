import SwiftUI

/// The three periods side by side; the selected one is raised.
struct PeriodControl: View {
    @Binding var selection: UsagePeriod
    let unit: CGFloat
    /// Whether the raised part slides to the period that is chosen.
    let animates: Bool

    @Namespace private var raised

    var body: some View {
        HStack(spacing: 0) {
            ForEach(UsagePeriod.allCases) { period in
                let isSelected = period == selection
                Button {
                    withAnimation(animates ? .snappy(duration: 0.28) : nil) {
                        selection = period
                    }
                } label: {
                    Text(period.title)
                        .conceptFont(13.5, weight: .semibold, unit: unit, relativeTo: .footnote)
                        .foregroundStyle(isSelected ? Theme.ink : Theme.mute)
                        .lineLimit(1)
                        .minimumScaleFactor(0.7)
                        .frame(maxWidth: .infinity, minHeight: 30 * unit)
                        .background {
                            if isSelected {
                                RoundedRectangle(cornerRadius: 9.5 * unit, style: .continuous)
                                    .fill(.white.opacity(0.17))
                                    .shadow(color: .black.opacity(0.3), radius: 3 * unit, y: unit)
                                    .matchedGeometryEffect(id: "raised", in: raised)
                            }
                        }
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityAddTraits(isSelected ? .isSelected : [])
                .accessibilityIdentifier("usage.period.\(period.barCount)")
            }
        }
        .padding(3 * unit)
        .background(.white.opacity(0.07), in: RoundedRectangle(cornerRadius: 12 * unit, style: .continuous))
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Period")
    }
}
