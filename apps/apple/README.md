# WitSelf for iPhone and iPad

One SwiftUI target supports iOS and iPadOS 18 or later. The first screen shows
the WitSelf mark, app version and build number. It works offline and has no
package, account, server or Local Cell dependencies.

## Run locally

1. Open `WitSelf.xcodeproj` in Xcode and choose the shared **WitSelf** scheme.
2. Select an iPhone or iPad simulator with an installed iOS runtime and press
   **⌘R**. Check the layout in portrait and landscape, in light and dark mode.
3. For a physical device, first confirm the provisional bundle identifier
   `ai.witwave.witself` and choose the development team under **Signing &
   Capabilities**. The project leaves the team unset.

To check the simulator build without booting a device, run this from `apps/apple` on a Mac with Xcode.

```sh
xcodebuild -project WitSelf.xcodeproj -scheme WitSelf -configuration Debug \
  -destination 'generic/platform=iOS Simulator' -sdk iphonesimulator \
  CODE_SIGNING_ALLOWED=NO build
```
