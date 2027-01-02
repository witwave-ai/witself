# WitSelf for iPhone and iPad

This folder holds two apps. This page is about WitSelf, the app for the people
who use Witself. [WitSelf HQ](WitSelfHQ/README.md), for the people who
run it, has a project of its own, `WitSelfHQ.xcodeproj`, and compiles some of
this app's files in place.

One SwiftUI target supports iOS and iPadOS 18 or later. The app has five
screens under a floating tab bar:

- **Now**: one agent at a time, its last 24 hours as a dial of seven rings
  around its picture, the seven counts of those hours, and the same hours in
  the agent's own words.
- **Usage**: the same agent over 24 hours, 7 days or 31 days. The plan and
  how much of it is used, a row of bars for each of the seven kinds, the AI
  tools the entries came from. Each kind is on its own scale, and the kinds
  are never added together.
- **Hub**: what the account runs on. A local hub runs on a computer of one's
  own, a managed hub is run by Witself; the code and the documents of the
  product call both a cell, the app never does. What the hub runs on stands in the
  middle, with one arc around it for each of its parts and a spoke to every
  agent; light runs along the spokes of those that are working. A tap on an
  agent opens it on the Now screen. Below are the hub's health and what it
  holds. A managed hub is shared with other accounts, so it shows only
  whether it is well and this account's part. The sample has one hub of each
  kind, and the menu that changes between them shows only where there is
  more than one. It is read-only.
- **Avatar**: the same agent's portrait as it is today and as it was. The
  ring around it is the avatar's life so far, one arc for each version, as
  long as the agent wore it. A finger on the ring goes back to that day, and
  the play button runs the life as a film in which only what changed draws
  itself. Below are the agent's own words about the version, what changed,
  the tool that drew it, and every version side by side. It is read-only.
- **Account**: where the data on screen lives, which in this build is the
  device itself, and the four agents with their tool and state; a tap on one
  opens it on the Now screen. Below them are the app's version and build
  number, and links to the privacy policy, the terms and the documentation,
  which open in the browser.

`AppTab.hasHub` and `AppTab.hasAvatar` are the switches that take the Hub and
the Avatar screen out of the app; the UI tests that look for a screen go out
with it.

Everything it shows is built-in sample data, marked "SAMPLE" next to each
screen's title. It works offline and has no package, account, server or
Local Cell dependencies. The look is dark only.

## Run locally

1. Open `WitSelf.xcodeproj` in Xcode and choose the shared **WitSelf** scheme.
2. Select an iPhone or iPad simulator with an installed iOS runtime and
   press **⌘R**. Check every screen in portrait and landscape. The tab bar
   is a pill along the bottom, or a rail on the leading side of a window
   that is wider than it is tall and under 560 points high, such as a phone
   held sideways. A screen has two columns when the room the tab bar leaves
   it is wider than it is tall and at least 590 points wide, otherwise one
   column, which on an iPad held upright is scaled up to fill the height.
   The smallest phone held sideways has 597. A screen fits itself to the
   height it is given: on the Now screen the dial takes the room the other
   parts leave, as the hub and the portrait do on their screens, and on the
   Usage screen the rows of the activity card give a little; the Account
   screen has room to spare. It scrolls only where its parts do not fit at
   their smallest: on a short screen or at a large text size. Check a larger
   text size too, for example with `xcrun simctl ui booted content_size
   extra-large`.
3. Press **⌘U** on each simulator. The shared scheme runs `WitSelfUITests`.
   `testLaunchAndLayout()` checks foreground launch and, in portrait and
   landscape, that the Now title, the five tabs, the titles of the other
   four screens and the version are visible and inside the window. The
   release checks require that test by name; keep the class and the method
   name. The other tests check that every screen fits an upright screen
   whole and does not scroll there, choose another agent on each screen,
   look at a hub of each kind, take the avatar back in time and play its
   film, start the app without the Hub and without the Avatar screen, read
   the Account screen's rows and find its links without following them,
   check that VoiceOver gets the dial as one element with its seven counts,
   wait for a sample entry to arrive, compare the Usage totals of each
   period with fixed numbers, on a Wednesday and, for a quiet Sunday as
   yesterday, on a Monday, open the app on the Usage tab by launch
   arguments, and start it with hours beyond the clock's 24, with numbers no
   clock has and with dates the calendar lacks. Every test starts the app at
   the standard text size, whatever the simulator is set to.
4. For a physical device, choose the development team under **Signing &
   Capabilities**. Keep the registered bundle ID `ai.witwave.witself`.
   The project leaves the team unset.

To check the simulator build without booting a device, run this from `apps/apple` on a Mac with Xcode.

```sh
xcodebuild -project WitSelf.xcodeproj -scheme WitSelf -configuration Debug \
  -destination 'generic/platform=iOS Simulator' -sdk iphonesimulator \
  CODE_SIGNING_ALLOWED=NO build
```

## Checks

`make check-apple`, run from the repository's root, is the app's own check.
It runs on a Mac with Xcode and on a machine without:

1. Every tracked file below `apps/apple` is a regular file, and none is
   signing material by its name: `*.p8`, `*.p12`, `*.pem`, `*.key`, `*.cer`,
   `*.mobileprovision` or `AuthKey_*`, in any letter case. The repository is
   public. This row goes by the name only. What a file holds is read by
   GitHub's secret scanning with push protection, which is on for this
   repository: it refuses a push that carries a known kind of key or token,
   and reports one that is already in the repository. When a push is
   refused, take the secret out of the commit; never choose the bypass. A
   real secret that has left this machine is replaced, not only removed. A
   made-up value in a test fixture is rewritten so that it does not look
   like a real key. No file's copy in the repository holds CR LF line
   endings either: where an attribute asks for LF, as it does for every
   `*.sh`, a fresh checkout of such a file reads as changed, and the
   product's checks that need a clean checkout then fail. Store the file
   with LF.
2. No tracked file holds a conflict marker.
3. Every tracked file is one a product release can take. A release packs the
   whole repository and refuses a name with a space or any other character
   outside letters, digits and `_@+.-`, a path deeper than 16 folders or
   longer than 512 bytes, and a file over 16 MiB. Xcode makes such names
   easily ("Preview Content", "Icon (1).png"): rename the file. Windows and
   macOS must also be able to check every file out, because the product is
   built and tested there and those jobs do not run for a change of the app
   alone: no name that Windows reserves for a device (`Aux.swift`, a folder
   named `Con`), none that ends in a period, no path over 200 bytes, and no
   two names that differ only in the case of their letters.
4. The release hooks are executable and parse, and the tests of the release
   script pass.
5. With Xcode, the app is built and its UI tests run in the iPhone 17 and the
   iPad Air 11-inch (M4) simulators, about seven minutes in all. Without
   Xcode this row prints one `NOT RUN check-apple-xcode:` line and the check
   passes without it; with `WITSELF_TEST_REQUIRE_XCODE=1` it fails instead.

`make check-local` selects this check alone, with Xcode required, for a
change that touches only this folder: regular files of the kinds that
`scripts/ci-product-scope.mjs` names (Swift sources, the project, assets,
the release scripts, documents), added, edited or deleted. A change of a
file's mode, a link, another kind of file such as a Go source, and a change
that also touches something outside this folder take the full `make check`
path, which runs this check too. In GitHub such a change runs the `apple`
job, rows 1 to 4: no GitHub runner builds the app. Xcode Cloud builds and
tests it for every beta.

To use other simulators, set `WITSELF_APPLE_DESTINATIONS` to one `xcodebuild`
destination per line, at least two. `WITSELF_APPLE_DERIVED_DATA` names the
build folder; the default is below `~/Library/Caches/witself/check-apple`.

## Sample data and launch arguments

The four sample agents and their days are generated in the app from a fixed
seed each, relative to the current hour: the dial looks right at any time of
day, and the same hour always gives the same picture. While the app is open,
a sample entry arrives every few seconds for the agents that are working, and
an hour the clock reaches starts empty. When the app comes back after more
than a minute away, it shows a fresh sample day, as a new launch at that
moment would; after a shorter absence it only brings the clock up to date.
Reduce Motion stops the pulse and the flashes; the counts still change.

The sample avatars are drawn in the style Witself gives its agents, on its
canvas of 512 by 512 and in its palette and layers: `SampleAvatars.swift`
holds the shapes of every version. An agent's avatar of today is its picture
on every screen. The versions' days are counted back from the current one.

The Usage screen's 24 hours are the dial's. Its longer periods count local
days: today is the dial's hours since midnight and yesterday holds the rest
of them, so the two screens never disagree. The days before that, and the
hours of yesterday that have left the dial, are drawn from the agent's seed
and the date: they are the same at every launch and quieter at weekends. The
plan, its limits, what each agent has stored and the shares by tool are fixed
sample values.

These launch arguments hold the screens steady for tests and screenshots:

- `-WSDemoHour 16.2` pins the clock to that hour of the day (here 16:12).
  A number beyond the clock's 24 is the hour of the day it comes to: 40.2 is
  16:12 as well. A pinned screen stays as it is, also after an absence.
- `-WSDemoDate 2026-12-30` pins the day.
- `-WSDemoStill 1` stops the sample entries, the counting seconds and the
  pulse.
- `-WSDemoTab usage` opens on that tab: `now`, `usage`, `hub`, `avatar` or
  `account`.
- `-WSDemoAgent juno` opens on that agent: `atlas`, `juno`, `pike` or
  `wren`.
- `-WSDemoPeriod 31` opens the Usage screen on that period: `24`, `7` or
  `31`.
- `-WSDemoFilm 0.4` holds the Avatar screen's film at that share of its
  length, from 0 to 1.
- `-WSDemoHub managed` opens the Hub screen on that kind of hub: `local` or
  `managed`. `-WSDemoHub 0` leaves the screen out.
- `-WSDemoAvatar 0` leaves the Avatar screen out.

## Source layout

New Swift files go under `WitSelf/Sources/`. The project registers that
folder once as a file-system-synchronized group, so a file added there joins
the app target without a project edit: `Theme` (colours, type, the card
surface), `Model` (the seven kinds, the periods, a calendar day, an avatar
and its film, the kinds of hub, the app's version), `Sample` (agents, their
days, usage and avatars, the hubs, the plan, launch arguments), `Shell` (the
tab bar and the measures the screens share), `Components` (pieces any screen
can use) and one folder per screen: `Now`, `Usage`, `Hub`, `Avatar` and
`Account`.

## Releases

See [TestFlight and App Store releases](RELEASING.md) for the mobile tag,
Xcode Cloud setup, release checks and separate public approval. A local build
or a merge to `main` alone does not distribute an app.
