import XCTest

final class WitSelfUITests: XCTestCase {
    /// The release pipeline requires this exact test, by name, on each device.
    @MainActor
    func testLaunchAndLayout() {
        continueAfterFailure = false
        let app = launchApp()

        let device = XCUIDevice.shared
        let original = device.orientation
        defer { device.orientation = original }

        for orientation in [UIDeviceOrientation.portrait, .landscapeLeft] {
            device.orientation = orientation
            let title = app.staticTexts["WitSelf"]
            let version = app.staticTexts.matching(NSPredicate(
                format: "label MATCHES %@",
                #"Version [0-9]+(?:\.[0-9]+){0,2} \([0-9]+(?:\.[0-9]+){0,2}\)"#
            )).element
            XCTAssertTrue(title.waitForExistence(timeout: 5))
            XCTAssertTrue(version.waitForExistence(timeout: 5))
            XCTAssertEqual(device.orientation, orientation)

            // An iPad window can have a different aspect ratio from the device.
            let window = app.windows.firstMatch.frame
            XCTAssertTrue(title.isHittable, "\(title.label) is obscured")
            XCTAssertTrue(window.contains(title.frame), "\(title.label) extends outside \(window)")
            XCTAssertLessThan(title.frame.maxY, version.frame.minY)

            // The version is the footer: on a short screen it is reached by scrolling.
            var swipes = 0
            while !(version.isHittable && window.contains(version.frame)), swipes < 4 {
                app.swipeUp()
                swipes += 1
            }
            XCTAssertTrue(version.isHittable, "\(version.label) is obscured")
            XCTAssertTrue(window.contains(version.frame), "\(version.label) extends outside \(window)")
            for _ in 0..<swipes {
                app.swipeDown()
            }
        }
    }

    @MainActor
    func testSwitchingToJuno() {
        continueAfterFailure = false
        let app = launchApp()

        let name = app.staticTexts["now.agentName"]
        XCTAssertTrue(name.waitForExistence(timeout: 5))
        XCTAssertEqual(name.label, "Atlas")
        XCTAssertTrue(app.buttons["Atlas"].isSelected)

        let juno = app.buttons["Juno"]
        XCTAssertTrue(juno.isHittable)
        XCTAssertFalse(juno.isSelected)
        juno.tap()

        XCTAssertTrue(juno.isSelected)
        XCTAssertFalse(app.buttons["Atlas"].isSelected)
        XCTAssertEqual(name.label, "Juno")
        XCTAssertTrue(dial(in: app).label.hasPrefix("Juno"))
    }

    @MainActor
    func testDialIsOneAccessibilityElement() {
        continueAfterFailure = false
        let app = launchApp()

        let dials = app.descendants(matching: .any).matching(identifier: "now.dial")
        XCTAssertTrue(dials.firstMatch.waitForExistence(timeout: 5))
        XCTAssertEqual(dials.count, 1)
        let dial = dials.firstMatch
        XCTAssertEqual(dial.elementType, .image)
        // Nothing inside it has anything to say: its rings, hand and picture are not read out.
        let spokenParts = dial.descendants(matching: .any).matching(NSPredicate(format: "label != %@", ""))
        XCTAssertEqual(spokenParts.count, 0, "the dial exposes its parts")
        XCTAssertTrue(dial.label.hasPrefix("Atlas"))
        // The sample day is pinned by the launch arguments, so its counts are fixed.
        XCTAssertEqual(
            dial.value as? String,
            "Last 24 hours: 574 operations, 126 transcripts, 48 facts, 10 memories, 2 secrets, 3 email, 12 messages."
        )
    }

    @MainActor
    func testSampleEntriesArrive() {
        continueAfterFailure = false
        // Not still: the sample agents keep working.
        let app = launchApp(still: false)

        let dial = dial(in: app)
        XCTAssertTrue(dial.waitForExistence(timeout: 5))
        let before = dial.value as? String
        XCTAssertNotNil(before)
        let changed = XCTNSPredicateExpectation(
            predicate: NSPredicate { _, _ in (dial.value as? String) != before },
            object: nil
        )
        XCTAssertEqual(XCTWaiter.wait(for: [changed], timeout: 30), .completed, "no sample entry arrived")
    }

    /// Launches on the sample day with the clock pinned to 16:12.
    @MainActor
    private func launchApp(still: Bool = true) -> XCUIApplication {
        let app = XCUIApplication()
        app.launchArguments += ["-WSDemoHour", "16.2"]
        if still {
            app.launchArguments += ["-WSDemoStill", "1"]
        }
        app.launch()
        XCTAssertTrue(app.wait(for: .runningForeground, timeout: 10))
        return app
    }

    @MainActor
    private func dial(in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: "now.dial").firstMatch
    }
}
