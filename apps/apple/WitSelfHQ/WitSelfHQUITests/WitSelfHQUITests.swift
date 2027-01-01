import XCTest

/// The Progress screen shows the report the build was made with, so these
/// tests look for the shape of its numbers, never for one number.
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
    private func launchApp(now: String? = nil, textSize: String = "UICTContentSizeCategoryL") -> XCUIApplication {
        let app = XCUIApplication()
        app.launchArguments += ["-AppleLanguages", "(en)", "-AppleLocale", "en_US"]
        app.launchArguments += ["-UIPreferredContentSizeCategoryName", textSize]
        if let now {
            app.launchArguments += ["-WSDemoNow", now]
        }
        app.launch()
        XCTAssertTrue(app.wait(for: .runningForeground, timeout: 10))
        return app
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
