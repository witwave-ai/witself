# WitSelf for iPhone and iPad

One SwiftUI target supports iOS and iPadOS 18 or later. The first screen shows
the WitSelf mark, app version and build number. It works offline and has no
package, account, server or Local Cell dependencies.

## Run locally

1. Open `WitSelf.xcodeproj` in Xcode and choose the shared **WitSelf** scheme.
2. Select an iPhone or iPad simulator with an installed iOS runtime and press
   **⌘R**. Check the layout in portrait and landscape, in light and dark mode.
3. Press **⌘U** on each simulator. The shared scheme runs
   `WitSelfUITests.testLaunchAndLayout()` in portrait and landscape. It checks
   foreground launch and that the title and version are visible and separated.
4. For a physical device, choose the development team under **Signing &
   Capabilities**. Keep the registered bundle ID `ai.witwave.witself`.
   The project leaves the team unset.

To check the simulator build without booting a device, run this from `apps/apple` on a Mac with Xcode.

```sh
xcodebuild -project WitSelf.xcodeproj -scheme WitSelf -configuration Debug \
  -destination 'generic/platform=iOS Simulator' -sdk iphonesimulator \
  CODE_SIGNING_ALLOWED=NO build
```

## Releases

See [TestFlight and App Store releases](RELEASING.md) for the mobile tag,
Xcode Cloud setup, release checks and separate public approval. A local build
or a merge to `main` alone does not distribute an app.
