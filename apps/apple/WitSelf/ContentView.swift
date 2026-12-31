import SwiftUI

/// The root of the app. Release 1 is one screen: Now.
struct ContentView: View {
    var body: some View {
        NowScreen()
    }
}

#Preview {
    ContentView()
        .preferredColorScheme(.dark)
}
