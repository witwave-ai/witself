# WitSelf HQ for iPhone and iPad

The app for the people who run Witself, and later for invited partners who
follow its progress. It is a second app next to [WitSelf](../README.md),
with its own project, name and bundle ID, `ai.witwave.witself.hq`. One
SwiftUI target supports iOS and iPadOS 18 or later. The look is dark only.

It has one screen so far, **Progress**: how much work goes on in the public
Witself repository.

- The number of changes, of releases, and of changes in the last 30 days. A
  change is a commit on `main`, which today is a whole pull request.
- Every day as a small square, brighter the more lines changed that day. A
  tap on a square reads the day out.
- The lines changed in each week as a bar, with a diamond under a week that
  brought a release. A tap on a bar makes the card lead with that week.
- The parts of the product the last 30 days went into, by the number of
  changes that touched each.
- The latest changes and releases.

On a phone held upright it is one narrow column. In any wider window, such as
a tablet, every card spans the window and the list of the latest is longer.

It is read-only. It has no account and no key, and nothing in it is private:
every number comes from the public repository, and the app names no person.

## Where the numbers come from

`progress/make_progress.py` reads the repository's history and its list of
releases and writes `progress.json`. The newest one is the only file on the
repository's branch `hq-progress`, and the app reads it from
`raw.githubusercontent.com`. That is the app's only network access.

The screen is never empty and never waits for the network
(`Sources/Feed/ProgressFeed.swift`). It opens with the newest numbers the
device has: the last file it received or, if newer, the one built into the
app. It asks for newer ones when it opens or comes back to the screen, every five
minutes while it is open (every minute after a trouble), when the connection
returns, and on a pull down.
While somebody waits for an answer, the pill beside the title says
"Updating…".

When the numbers do not come, the ones on screen stay. A notice says what is
wrong, how old they are, and offers to try again: no connection, no answer
in time, GitHub not answering, a damaged file, a file for a newer app, or a
file nobody has renewed for 26 hours. A trouble that may pass is first tried
again, up to three times within about twelve seconds. The notice goes away
by itself once a check succeeds. A file is checked before it is shown, and
never replaces a newer one.

To bring the built-in file up to date, run this from this folder with the
whole history fetched:

```sh
gh api --paginate 'repos/witwave-ai/witself/releases?per_page=100' \
  --jq '.[] | select(.draft | not) | {tag_name, published_at}' > /tmp/releases.jsonl
python3 progress/make_progress.py --releases /tmp/releases.jsonl \
  --out WitSelfHQ/Sources/Progress/progress.json
```

The script says what counts as a line of work: lock files, pictures, recorded
test data and JSON are left out. Days are those of the project's time zone. A
change's title is the first part of its commit message; "…" marks what is cut
off. The script's tests run in its folder with `python3 -B -m unittest`.

## Run and test

Open `../WitSelfHQ.xcodeproj` and run the shared **WitSelfHQ** scheme. Its
UI tests start the app on an iPhone or iPad simulator, upright and sideways,
read what the charts tell VoiceOver, tap a week, set the clock to another
year, try the largest text size, and rehearse an answer and every trouble
without a network. They hold for any `progress.json`.

`make check-apple` does not build this app yet: run its tests by hand, on an
iPhone and on an iPad simulator, before a merge.

Launch arguments for tests and screenshots: `-WSDemoNow 2027-01-01T22:45:00Z`
pins the clock, and `-WSDemoFeed off` asks nobody for newer numbers.
`arrives`, `recovers`, `offline`, `slow`, `unavailable`, `damaged`,
`needs-update` and `old` in place of `off` rehearse an answer or a trouble.

## Source layout

New Swift files go under `WitSelfHQ/Sources/`, which the project registers
as a file-system-synchronized group: `Model` (the report, its weeks, the words
for a moment, launch arguments), `Feed` (newer numbers and what can keep them
away), `Theme` (the colours) and one folder per
screen.

The look is the WitSelf app's. The project compiles eleven of that app's
files in place, listed under "Shared with WitSelf": type and card surfaces, the
card title, the screen title, the background and the measures a screen shares.
The colours are its own: amber where the WitSelf app is green, in
`Sources/Theme/ThemeColors.swift`. The icon is the WitSelf mark in a shield. A change
to one of them changes both apps, so build both. Nothing else is shared, and
neither app can read the other's data.
