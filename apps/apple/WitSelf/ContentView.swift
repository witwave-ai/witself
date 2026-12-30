import SwiftUI

struct ContentView: View {
    var body: some View {
        GeometryReader { space in
            ScrollView {
                VStack(spacing: 16) {
                    Spacer(minLength: 0)

                    Image("BrandMark")
                        .resizable()
                        .scaledToFit()
                        .frame(width: 84, height: 84)
                        .accessibilityHidden(true)

                    Text("WitSelf")
                        .font(.system(.largeTitle, design: .rounded, weight: .bold))
                        .lineLimit(1)
                        .minimumScaleFactor(0.5)
                        .accessibilityAddTraits(.isHeader)

                    Spacer(minLength: 0)

                    if let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String,
                       let build = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String {
                        Text("Version \(version) (\(build))")
                            .font(.system(.caption, design: .monospaced))
                            .foregroundStyle(.secondary)
                            .multilineTextAlignment(.center)
                    }
                }
                .padding(20)
                .frame(maxWidth: .infinity, minHeight: space.size.height)
            }
            .scrollBounceBehavior(.basedOnSize)
        }
        .background {
            Color("LaunchBackground").ignoresSafeArea()
            DotGrid()
        }
    }
}

private struct DotGrid: View {
    var body: some View {
        Canvas { context, size in
            var dots = Path()
            for x in stride(from: 0, through: size.width, by: 16) {
                for y in stride(from: 0, through: size.height, by: 16) {
                    dots.addEllipse(in: CGRect(x: x, y: y, width: 1.5, height: 1.5))
                }
            }
            context.fill(dots, with: .color(.primary.opacity(0.14)))
        }
        .frame(width: 480, height: 480)
        .mask {
            RadialGradient(colors: [.black, .clear], center: .center, startRadius: 55, endRadius: 240)
        }
        .accessibilityHidden(true)
    }
}

#Preview {
    ContentView()
}

#Preview("Dark · Large Text") {
    ContentView()
        .preferredColorScheme(.dark)
        .environment(\.dynamicTypeSize, .accessibility3)
}
