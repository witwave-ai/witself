# WitSelf for iPhone and iPad

One SwiftUI target supports iOS and iPadOS 18 or later. The app has one screen,
**Now**: one agent at a time, its last 24 hours as a dial of seven rings around
its picture, the seven counts of those hours, the same hours in the agent's
own words, and the app version and build number as a footer. Everything it shows is built-in
sample data, marked "SAMPLE" next to the wordmark. It works offline and has no
package, account, server or Local Cell dependencies. The look is dark only.

## Run locally

1. Open `WitSelf.xcodeproj` in Xcode and choose the shared **WitSelf** scheme.
2. Select an iPhone or iPad simulator with an installed iOS runtime and press
   **⌘R**. Check the layout in portrait and landscape: two columns (dial
   left, cards right) when the window is wider than it is tall and at least
   640 points wide, otherwise one column. On a phone the column scrolls where
   the screen is short; on an iPad held upright it is scaled up to fill the
   height.
3. Press **⌘U** on each simulator. The shared scheme runs `WitSelfUITests`.
   `testLaunchAndLayout()` checks foreground launch and, in portrait and
   landscape, that the title and the version are visible and inside the
   window. The release checks require that test by name; keep the class and
   the method name. The other tests switch to another agent, check that
   VoiceOver gets the dial as one element with its seven counts, and wait for
   a sample entry to arrive.
4. For a physical device, choose the development team under **Signing &
   Capabilities**. Keep the registered bundle ID `ai.witwave.witself`.
   The project leaves the team unset.

To check the simulator build without booting a device, run this from `apps/apple` on a Mac with Xcode.

```sh
xcodebuild -project WitSelf.xcodeproj -scheme WitSelf -configuration Debug \
  -destination 'generic/platform=iOS Simulator' -sdk iphonesimulator \
  CODE_SIGNING_ALLOWED=NO build
```

## Sample data and launch arguments

The four sample agents and their days are generated in the app from a fixed
seed each, relative to the current hour: the dial looks right at any time of
day, and the same hour always gives the same picture. While the app is open,
a sample entry arrives every few seconds for the agents that are working, and
an hour the clock reaches starts empty. When the app comes back after more
than a minute away, it shows a fresh sample day, as a new launch at that
moment would; after a shorter absence it only brings the clock up to date.
Reduce Motion stops the pulse and the flashes; the counts still change.

Two launch arguments hold the screen steady for tests and screenshots:

- `-WSDemoHour 16.2` pins the clock to that hour of the day (here 16:12).
  A pinned screen stays as it is, also after an absence.
- `-WSDemoStill 1` stops the sample entries, the counting seconds and the
  pulse.

## Source layout

New Swift files go under `WitSelf/Sources/`. The project registers that folder
once as a file-system-synchronized group, so a file added there joins the app
target without a project edit: `Theme` (colours, type, the card surface),
`Model` (the seven kinds), `Sample` (agents, the day generator, launch
arguments), `Components` (pieces any screen can use) and one folder per
screen, today `Now`.

## Releases

See [TestFlight and App Store releases](RELEASING.md) for the mobile tag,
Xcode Cloud setup, release checks and separate public approval. A local build
or a merge to `main` alone does not distribute an app.
