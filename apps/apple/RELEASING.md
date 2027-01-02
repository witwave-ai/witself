# WitSelf mobile releases

One approved `witself-ios-companion-X.Y.Z-beta.N` tag on a reviewed, green `main`
commit requests one iPhone and iPad candidate. The tag has its own sequence.
The number shown in the app comes from Xcode Cloud. A beta never requests a
public release. The [main product workflow](../../.github/workflows/release.yml)
uses `v*`, so keep those tags separate. [WitSelf HQ](#witself-hq) is released
the same way with tags of its own.

## Set up once

Apple stores [the workflow](https://developer.apple.com/documentation/xcode/configuring-your-first-xcode-cloud-workflow)
in Xcode Cloud. The [shared manifest](WitSelf.xcodeproj/xcshareddata/xcodecloud/manifest.json)
links Xcode to the existing product. Open **Integrate → Manage Workflows**
and edit **WitSelf TestFlight**. Keep automatic starts off until the hooks
are on green `main` and the mobile tag rules are verified.

1. Get the organization owner's approval for Apple's
   [GitHub connection](https://developer.apple.com/documentation/xcode/connecting-xcode-cloud-to-github).
   Select only `witwave-ai/witself`. This grants access to the whole selected
   repository. Never put a signing key or GitHub token in the project.
2. Before enabling distribution, restrict creation of `witself-ios-*` tags
   to approved release managers and prevent updates and deletions. Verify
   the rules with the owner. The scripts come from the tagged commit, so they
   cannot authorize the person creating it. Apple's
   [Tag Changes](https://developer.apple.com/documentation/xcode/configuring-start-conditions)
   also fires on updates.
3. Open `apps/apple/WitSelf.xcodeproj` in Xcode on the development Mac. Use
   the existing **Witwave LLC** product **WitSelf** (`ai.witwave.witself`),
   automatic signing and the shared **WitSelf** scheme. Confirm signing
   works from a clean checkout. If setup requires a first branch build,
   use a separate build-only onboarding workflow, then disable it.
4. Configure the following [distribution workflow](https://developer.apple.com/documentation/xcode/creating-a-workflow-that-builds-your-app-for-distribution).
   Stay on the included [Xcode Cloud plan](https://developer.apple.com/xcode-cloud/).
   Check the team's remaining hours before starting a beta.

| Setting | Value |
| --- | --- |
| Name and platform | `WitSelf TestFlight`, iOS |
| General | Restrict Editing, Clean, a supported Xcode with `xcresulttool get test-results` |
| Only start condition | Tag Changes, **Tags beginning with** `witself-ios-companion-`. The shorter `witself-ios-` would start this workflow for WitSelf HQ's tags too, only for its hook to stop it. Remove default branch, PR and schedule triggers. |
| Test | Two **Required to Pass** actions with scheme settings. Use one simulator per action, iPhone 17 and iPad Air 11-inch (M4). Keep the launch test free of retries. |
| Archive | iOS, Release, **App Store Connect** (called **TestFlight and App Store** in earlier versions). Use Apple's managed signing. |
| Successful build post-action | TestFlight Internal Testing → **WitSelf Internal** only. No external group or App Store submission. |

In App Store Connect → WitSelf → Xcode Cloud → Settings → Build Number, set
[Next Build Number](https://developer.apple.com/documentation/xcode/setting-the-next-build-number-for-xcode-cloud-builds/)
above all existing uploads for the version. The first manual beta was
`0.1.0 (2)`, so start at **3 or higher** for that version. Leave Cloud in
charge of incrementing. The group's [automatic distribution checkbox](https://developer.apple.com/help/app-store-connect/test-a-beta-version/add-internal-testers/)
alone does not enroll Cloud builds. Verify the explicit post-action.

## Request a beta

Run the [app's check](README.md#checks) at the reviewed revision. Run the
commands below from `apps/apple` on a clean Mac checkout of the reviewed
upstream `main` commit, after fetching upstream `main`. Substitute the next
unused sequence for the example. These commands make no Git or Apple changes.
WitSelf is the companion app. Its betas up to `witself-ios-0.1.0-beta.8` were
tagged without that name. They keep their tags, and the sequence goes on at 9.

```sh
(cd ci_scripts && /usr/bin/python3 -B -m unittest -v)
/usr/bin/python3 -B ci_scripts/release.py preflight witself-ios-companion-0.1.0-beta.9
```

Preflight checks the Release settings, the commit's place on upstream
`main`, the unused remote tag, the exact GitHub `ci.yml` main push and six
required job results. The commit need not be main's newest: the product
merges to the same branch, so main may have moved on since the app's change
was checked. It must be one of main's own commits (the ones main's CI ran
for, not a commit that reached main inside a merge), and it must contain the
commit of every tag issued for the same app so far, so that a beta never goes
back to an earlier state of the app. After the regular repository checks and
explicit approval of **both tag and SHA**, the release manager creates that
tag on that exact SHA and pushes only that ref. Never move or reuse an issued
tag.

The [post-clone hook](ci_scripts/ci_post_clone.sh) checks the Cloud identity,
checkout and tag. Before archiving it independently verifies that this SHA
passed main CI, even if main has since advanced. It then sets the build
number in the temporary Cloud project to `CI_BUILD_NUMBER` before archiving. Local preflight leaves the project
untouched. The read-only GitHub queries
use the public API. Missing results or API errors stop the release. Review
`REQUIRED_JOBS` when changing the repository's checks.

Test and Archive [can run in parallel](https://developer.apple.com/videos/play/wwdc2022/110374/?time=677).
The [post-build hook](ci_scripts/ci_post_xcodebuild.sh) rejects an unsuccessful
build, a missing or skipped launch test on a test destination, or mismatched
app metadata in the archive. A successful archive alone proves neither test
success nor delivery. Check that both required test actions passed before
accepting a beta. If a check fails, hold distribution, inspect the failing
action and verify the group received no failed build.

The current offline shell declares [no non-exempt encryption](https://developer.apple.com/documentation/bundleresources/information-property-list/itsappusesnonexemptencryption).
Reassess the declaration and matching archive check when adding dependencies,
networking or cryptography.

## WitSelf HQ

[WitSelf HQ](WitSelfHQ/README.md) is a second app with its own Xcode Cloud
product, App Store Connect record and testers. Everything above applies to it,
with these values instead:

| Setting | Value |
| --- | --- |
| Project | `apps/apple/WitSelfHQ.xcodeproj` |
| Product and scheme | **WitSelf HQ** (`ai.witwave.witself.hq`), the shared **WitSelfHQ** scheme |
| Workflow | `WitSelf HQ TestFlight` |
| Only start condition | Tag Changes, **Tags beginning with** `witself-ios-hq-` |
| Successful build post-action | TestFlight Internal Testing → **WitSelf HQ Internal** only |
| Next Build Number | **2 or higher** for `0.1.0` |
| Tag | `witself-ios-hq-X.Y.Z-beta.N`, with a sequence of its own |

The app's check does not build HQ. Run [HQ's own tests](WitSelfHQ/README.md)
at the reviewed revision before its tag.

Xcode Cloud [knows one `ci_scripts` folder](https://developer.apple.com/documentation/xcode/writing-custom-build-scripts)
in a repository and looks for it beside the project it opens. So both projects
are in `apps/apple` and share [release.py](ci_scripts/release.py), which tells
the apps apart by the tag. Keep them there: without its hooks a workflow would
hand testers a build that nothing checked. The log of each Cloud action shows
the hook's own line, such as `Checked witself-ios-hq-0.1.0-beta.1`.

Both apps' tags begin with `witself-ios-` on purpose. The tag rules on GitHub and the
product's release tooling already treat every such tag as an app's.

HQ reads one public file over HTTPS with the system's own networking and has no
cryptography of its own, so it gives the same answer about encryption. Reassess
it when that changes.

## Prove delivery, then decide on the App Store

For **two successive approved tags**, record tag, SHA, GitHub run, Cloud run,
both simulator results, the processed version/build and group availability.
On each iPhone and iPad enable TestFlight automatic updates for WitSelf.
Open the app and check the displayed build on both devices for each round.
Record a manual install separately. Do not count group availability as an
automatic update on either device.

The original internal-only build cannot go to the Store. For a later
eligible build, confirm useful [minimum functionality](https://developer.apple.com/app-store/review/guidelines/#minimum-functionality),
privacy disclosures, export compliance, screenshots, support and reviewer
access. Match the App Store version to the tested binary, select that exact
build and choose [manual release](https://developer.apple.com/help/app-store-connect/manage-your-apps-availability/select-an-app-store-version-release-option/).
Get the owner's approval to submit to App Review and separate explicit approval
to publish after review. Any rebuilt binary goes through beta validation again.
