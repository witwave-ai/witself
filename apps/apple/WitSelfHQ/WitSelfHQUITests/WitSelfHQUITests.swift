import XCTest

/// The tests ask no network: the Progress screen shows the report the build
/// was made with, or rehearses an answer. They look for the shape of its
/// numbers, never for one number.
final class WitSelfHQUITests: XCTestCase {
    /// The same name as in the WitSelf app, for a release check to require.
    @MainActor
    func testLaunchAndLayout() {
        continueAfterFailure = false
        let app = launchApp()

        let device = XCUIDevice.shared
        let original = device.orientation
        defer { device.orientation = original }

        for orientation in [UIDeviceOrientation.portrait, .landscapeLeft] {
            device.orientation = orientation
            let title = element("progress.title", in: app)
            XCTAssertTrue(title.waitForExistence(timeout: 5))
            XCTAssertEqual(device.orientation, orientation)

            // An iPad window can have a different aspect ratio from the device.
            let window = app.windows.firstMatch.frame
            assertOnScreen(title, in: window)
            assertOnScreen(element("progress.last", in: app), in: window)
            for total in ["progress.changes", "progress.releases", "progress.lately"] {
                assertOnScreen(element(total, in: app), in: window)
            }
            for card in ["progress.days", "progress.weeks", "progress.parts", "progress.latest"] {
                let card = element(card, in: app)
                XCTAssertTrue(card.exists)
                XCTAssertGreaterThanOrEqual(card.frame.minX, window.minX)
                XCTAssertLessThanOrEqual(card.frame.maxX, window.maxX)
            }

            // The version stands at the foot of the page, reached by
            // scrolling where the page is longer than the window.
            let version = app.staticTexts.matching(NSPredicate(
                format: "label MATCHES %@",
                #"Version [0-9]+(?:\.[0-9]+){0,2} \([0-9]+(?:\.[0-9]+){0,2}\)"#
            )).element
            XCTAssertTrue(version.exists)
            XCTAssertLessThan(title.frame.maxY, version.frame.minY)
            reach(version, in: app, window: window)
        }
    }

    /// VoiceOver gets each chart as one element with its reading.
    @MainActor
    func testWhatTheChartsSay() {
        continueAfterFailure = false
        let app = launchApp()

        let days = element("progress.days", in: app)
        XCTAssertTrue(days.waitForExistence(timeout: 5))
        assertValue(of: days, matches: "[0-9]+ of [0-9]+ days brought finished work, [A-Z][a-z]{2} [0-9]+: [0-9,]+ lines? changed")
        assertValue(
            of: element("progress.weeks", in: app),
            matches: "[0-9,]+ lines changed, (this week so far|week of [A-Z][a-z]{2} [0-9]+), [0-9]+ releases?"
        )
        for total in ["progress.changes", "progress.releases", "progress.lately"] {
            assertValue(of: element(total, in: app), matches: "[0-9,]+")
        }
        XCTAssertGreaterThan(all("progress.part", in: app).count, 3)
        // A wide window lists more of them.
        XCTAssertTrue([6, 10].contains(all("progress.entry", in: app).count))
    }

    /// A tap on a bar makes the card lead with that week, and a second tap
    /// goes back to the current one.
    @MainActor
    func testAWeekIsReadByATap() {
        continueAfterFailure = false
        let app = launchApp()

        let weeks = element("progress.weeks", in: app)
        XCTAssertTrue(weeks.waitForExistence(timeout: 5))
        let current = weeks.value as? String
        let bar = weeks.coordinate(withNormalizedOffset: CGVector(dx: 0.3, dy: 0.55))

        bar.tap()
        assertValue(of: weeks, matches: "[0-9,]+ lines changed, week of .*")
        XCTAssertNotEqual(weeks.value as? String, current)

        bar.tap()
        let back = XCTNSPredicateExpectation(
            predicate: NSPredicate { _, _ in MainActor.assumeIsolated { weeks.value as? String == current } },
            object: nil
        )
        XCTAssertEqual(XCTWaiter.wait(for: [back], timeout: 5), .completed)
    }

    /// The words for a moment follow the clock: what is "today" at one moment
    /// is a date a month later.
    @MainActor
    func testWordsFollowTheClock() {
        continueAfterFailure = false
        let app = launchApp(now: "2031-05-06T12:00:00Z")

        let last = element("progress.last", in: app)
        XCTAssertTrue(last.waitForExistence(timeout: 5))
        XCTAssertNotNil(last.label.range(of: #"^Last change [A-Z][a-z]{2} [0-9]+$"#, options: .regularExpression), last.label)
        // The report's last 30 days are no longer the reader's.
        let lately = element("progress.lately", in: app).label
        XCTAssertNotNil(lately.range(of: #"^changes, 30 days to [A-Z][a-z]{2} [0-9]+$"#, options: .regularExpression), lately)
        // The current week is no longer the report's last.
        assertValue(of: element("progress.weeks", in: app), matches: "[0-9,]+ lines changed, week of .*")
    }

    /// The screen opens with the numbers it has, says that it is asking, and
    /// takes the newer ones over when they arrive.
    @MainActor
    func testNewerNumbersArrive() {
        continueAfterFailure = false
        let still = launchApp()
        let before = count(element("progress.changes", in: still))
        XCTAssertFalse(element("progress.checked", in: still).exists)
        still.terminate()

        let app = launchApp(feed: "arrives")
        XCTAssertTrue(element("progress.updating", in: app).waitForExistence(timeout: 8))
        XCTAssertTrue(element("progress.last", in: app).waitForExistence(timeout: 30))
        XCTAssertEqual(count(element("progress.changes", in: app)), before + 1)
        XCTAssertTrue(element("progress.checked", in: app).exists)
        XCTAssertFalse(element("progress.notice", in: app).exists)
    }

    /// Without a connection the numbers stay, the screen says why, and "Try
    /// again" brings the newer ones once there is an answer.
    @MainActor
    func testNoConnectionThenTryAgain() {
        continueAfterFailure = false
        let app = launchApp(feed: "recovers")
        let notice = element("progress.notice", in: app)
        XCTAssertTrue(notice.waitForExistence(timeout: 10))
        XCTAssertTrue(notice.label.hasPrefix("No internet connection"), notice.label)
        let window = app.windows.firstMatch.frame
        assertOnScreen(notice, in: window)
        let before = count(element("progress.changes", in: app))
        for card in ["progress.days", "progress.weeks", "progress.parts", "progress.latest"] {
            XCTAssertTrue(element(card, in: app).exists)
        }

        let retry = element("progress.retry", in: app)
        assertOnScreen(retry, in: window)
        retry.tap()
        XCTAssertTrue(notice.waitForNonExistence(timeout: 10))
        XCTAssertEqual(count(element("progress.changes", in: app)), before + 1)
    }

    /// Every trouble is told from the others and leaves the numbers on screen,
    /// also at the largest text size. The damaged file and the one for a newer
    /// app are real files, read as GitHub's are.
    @MainActor
    func testEveryTroubleKeepsTheNumbers() {
        continueAfterFailure = false
        let troubles = [
            "slow": "GitHub is taking too long", "unavailable": "GitHub is not answering",
            "damaged": "The new numbers arrived damaged", "needs-update": "The new numbers need a newer app",
            "old": "No new numbers since",
        ]
        let still = launchApp()
        let before = count(element("progress.changes", in: still))
        still.terminate()
        for (feed, words) in troubles.sorted(by: { $0.key < $1.key }) {
            let app = launchApp(textSize: "UICTContentSizeCategoryAccessibilityXXXL", feed: feed)
            let notice = element("progress.notice", in: app)
            // One that may pass is tried again before it is shown.
            XCTAssertTrue(notice.waitForExistence(timeout: 20), feed)
            XCTAssertTrue(notice.label.hasPrefix(words), notice.label)
            let window = app.windows.firstMatch.frame
            assertOnScreen(notice, in: window)
            assertOnScreen(element("progress.retry", in: app), in: window)
            XCTAssertEqual(count(element("progress.changes", in: app)), before, feed)
            app.terminate()
        }
    }

    /// At the largest text size the app takes, nothing leaves the window.
    @MainActor
    func testLargeText() {
        continueAfterFailure = false
        let app = launchApp(textSize: "UICTContentSizeCategoryAccessibilityXXXL")

        let title = element("progress.title", in: app)
        XCTAssertTrue(title.waitForExistence(timeout: 5))
        let window = app.windows.firstMatch.frame
        assertOnScreen(title, in: window)
        assertOnScreen(element("progress.last", in: app), in: window)
        for entry in all("progress.entry", in: app).allElementsBoundByIndex {
            XCTAssertGreaterThanOrEqual(entry.frame.minX, window.minX)
            XCTAssertLessThanOrEqual(entry.frame.maxX, window.maxX)
        }
        reach(element("progress.version", in: app), in: app, window: window)
    }

    // MARK: Helpers

    /// Launches in US English at the standard text size, whatever the device
    /// is set to.
    @MainActor
    private func launchApp(
        now: String? = nil,
        textSize: String = "UICTContentSizeCategoryL",
        feed: String = "off"
    ) -> XCUIApplication {
        let app = XCUIApplication()
        app.launchArguments += ["-AppleLanguages", "(en)", "-AppleLocale", "en_US"]
        app.launchArguments += ["-UIPreferredContentSizeCategoryName", textSize, "-WSDemoFeed", feed]
        if let now {
            app.launchArguments += ["-WSDemoNow", now]
        }
        app.launch()
        XCTAssertTrue(app.wait(for: .runningForeground, timeout: 10))
        return app
    }

    /// The number an element reads out.
    @MainActor
    private func count(_ element: XCUIElement) -> Int {
        XCTAssertTrue(element.waitForExistence(timeout: 5))
        return Int((element.value as? String ?? "").replacing(",", with: "")) ?? -1
    }

    @MainActor
    private func all(_ identifier: String, in app: XCUIApplication) -> XCUIElementQuery {
        app.descendants(matching: .any).matching(identifier: identifier)
    }

    /// The element with an identifier, whatever kind of element it is.
    @MainActor
    private func element(_ identifier: String, in app: XCUIApplication) -> XCUIElement {
        all(identifier, in: app).firstMatch
    }

    /// The element is where a finger reaches it, and whole inside the window.
    @MainActor
    private func assertOnScreen(
        _ element: XCUIElement,
        in window: CGRect,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        XCTAssertTrue(element.isHittable, "\(element.label) is obscured", file: file, line: line)
        XCTAssertTrue(
            window.contains(element.frame),
            "\(element.label) extends outside \(window)",
            file: file,
            line: line
        )
    }

    /// The element at the foot of the page can be seen whole: at once, or by
    /// scrolling down to it. Scrolls back up afterwards.
    @MainActor
    private func reach(
        _ element: XCUIElement,
        in app: XCUIApplication,
        window: CGRect,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        var swipes = 0
        while !(element.isHittable && window.contains(element.frame)), swipes < 8 {
            app.swipeUp()
            swipes += 1
        }
        assertOnScreen(element, in: window, file: file, line: line)
        for _ in 0..<swipes {
            app.swipeDown()
        }
    }

    /// The element comes to read something of this form: a change is animated.
    @MainActor
    private func assertValue(
        of element: XCUIElement,
        matches pattern: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let reads = {
            element.exists && (element.value as? String)?
                .range(of: "^(\(pattern))$", options: .regularExpression) != nil
        }
        // An expectation is first looked at after a second: look now.
        guard !reads() else { return }
        let waited = XCTNSPredicateExpectation(
            predicate: NSPredicate { _, _ in MainActor.assumeIsolated { reads() } }, object: nil
        )
        guard XCTWaiter.wait(for: [waited], timeout: 5) != .completed else { return }
        let found = element.exists ? String(describing: element.value) : "nothing: it is missing"
        XCTFail("expected \(pattern), found \(found)", file: file, line: line)
    }
}
