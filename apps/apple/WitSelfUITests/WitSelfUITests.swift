import XCTest

final class WitSelfUITests: XCTestCase {
    private static let kinds = ["ops", "trn", "fct", "mem", "sec", "eml", "msg"]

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
            let nowTab = element("tab.now", in: app)
            let usageTab = element("tab.usage", in: app)
            let hubTab = element("tab.hub", in: app)
            let avatarTab = element("tab.avatar", in: app)
            let accountTab = element("tab.account", in: app)
            XCTAssertTrue(title.waitForExistence(timeout: 5))
            XCTAssertEqual(device.orientation, orientation)

            // An iPad window can have a different aspect ratio from the device.
            let window = app.windows.firstMatch.frame

            // The Now screen, with the tab bar over it.
            assertOnScreen(title, in: window)
            assertOnScreen(nowTab, in: window)
            assertOnScreen(usageTab, in: window)
            assertOnScreen(hubTab, in: window)
            assertOnScreen(avatarTab, in: window)
            assertOnScreen(accountTab, in: window)
            XCTAssertTrue(nowTab.isSelected)
            XCTAssertFalse(usageTab.isSelected)
            XCTAssertFalse(accountTab.isSelected)

            usageTab.tap()
            let usageTitle = element("usage.title", in: app)
            XCTAssertTrue(usageTitle.waitForExistence(timeout: 5))
            XCTAssertTrue(usageTab.isSelected)
            XCTAssertFalse(nowTab.isSelected)
            assertOnScreen(usageTitle, in: window)
            reach(tools(in: app), in: app, window: window)

            // The Hub screen, from its title down to its last card.
            hubTab.tap()
            let hubTitle = element("hub.title", in: app)
            XCTAssertTrue(hubTitle.waitForExistence(timeout: 5))
            XCTAssertTrue(hubTab.isSelected)
            XCTAssertFalse(usageTab.isSelected)
            assertOnScreen(hubTitle, in: window)
            reach(labelled("Software", in: app), in: app, window: window)

            // The Avatar screen, from its title down to the film's button.
            avatarTab.tap()
            let avatarTitle = element("avatar.title", in: app)
            XCTAssertTrue(avatarTitle.waitForExistence(timeout: 5))
            XCTAssertTrue(avatarTab.isSelected)
            XCTAssertFalse(hubTab.isSelected)
            assertOnScreen(avatarTitle, in: window)
            reach(element("avatar.play", in: app), in: app, window: window)

            // The Account screen, from its title past the version to the last
            // link at its foot.
            accountTab.tap()
            let accountTitle = element("account.title", in: app)
            let version = app.staticTexts.matching(NSPredicate(
                format: "label MATCHES %@",
                #"Version [0-9]+(?:\.[0-9]+){0,2} \([0-9]+(?:\.[0-9]+){0,2}\)"#
            )).element
            XCTAssertTrue(accountTitle.waitForExistence(timeout: 5))
            XCTAssertTrue(version.waitForExistence(timeout: 5))
            XCTAssertTrue(accountTab.isSelected)
            XCTAssertFalse(avatarTab.isSelected)
            assertOnScreen(accountTitle, in: window)
            XCTAssertLessThan(accountTitle.frame.maxY, version.frame.minY)
            reach(version, in: app, window: window)
            reach(element("account.page.documentation", in: app), in: app, window: window)

            nowTab.tap()
            XCTAssertTrue(title.waitForExistence(timeout: 5))
            XCTAssertTrue(nowTab.isSelected)
        }
    }

    /// At the standard text size every screen fits an upright screen whole:
    /// nothing lies under the tab bar, and a swipe moves nothing, because
    /// there is nothing to scroll to.
    @MainActor
    func testScreensFitUpright() throws {
        continueAfterFailure = false
        let app = launchApp()

        let device = XCUIDevice.shared
        let original = device.orientation
        defer { device.orientation = original }
        device.orientation = .portrait

        let title = app.staticTexts["WitSelf"]
        XCTAssertTrue(title.waitForExistence(timeout: 5))
        let window = app.windows.firstMatch.frame
        // A shorter screen than an iPhone 13 mini's scrolls, and may. A
        // larger phone with its display zoomed is as tall as the mini.
        try XCTSkipIf(window.height < 812, "a screen \(window.height) points tall scrolls")
        let bar = element("tab.bar", in: app)
        XCTAssertTrue(bar.exists)

        let words = element("now.ownWords", in: app)
        XCTAssertTrue(words.exists)
        assertOnScreen(title, in: window)
        XCTAssertLessThanOrEqual(words.frame.maxY, bar.frame.minY, "the Now screen runs under the tab bar")
        assertStaysPut(title, in: app, "the Now screen scrolls")

        element("tab.usage", in: app).tap()
        let usageTitle = element("usage.title", in: app)
        XCTAssertTrue(usageTitle.waitForExistence(timeout: 5))
        XCTAssertTrue(tools(in: app).exists)
        assertOnScreen(usageTitle, in: window)
        XCTAssertLessThanOrEqual(
            tools(in: app).frame.maxY, bar.frame.minY, "the Usage screen runs under the tab bar"
        )
        assertStaysPut(usageTitle, in: app, "the Usage screen scrolls")

        element("tab.hub", in: app).tap()
        let hubTitle = element("hub.title", in: app)
        let facts = element("hub.facts", in: app)
        XCTAssertTrue(hubTitle.waitForExistence(timeout: 5))
        XCTAssertTrue(facts.exists)
        assertOnScreen(hubTitle, in: window)
        XCTAssertLessThanOrEqual(facts.frame.maxY, bar.frame.minY, "the Hub screen runs under the tab bar")
        assertStaysPut(hubTitle, in: app, "the Hub screen scrolls")

        element("tab.avatar", in: app).tap()
        let avatarTitle = element("avatar.title", in: app)
        let evolution = element("avatar.evolution", in: app)
        XCTAssertTrue(avatarTitle.waitForExistence(timeout: 5))
        XCTAssertTrue(evolution.exists)
        assertOnScreen(avatarTitle, in: window)
        XCTAssertLessThanOrEqual(evolution.frame.maxY, bar.frame.minY, "the Avatar screen runs under the tab bar")
        assertStaysPut(avatarTitle, in: app, "the Avatar screen scrolls")

        element("tab.account", in: app).tap()
        let accountTitle = element("account.title", in: app)
        let lastLink = element("account.page.documentation", in: app)
        XCTAssertTrue(accountTitle.waitForExistence(timeout: 5))
        XCTAssertTrue(lastLink.exists)
        assertOnScreen(accountTitle, in: window)
        XCTAssertLessThanOrEqual(lastLink.frame.maxY, bar.frame.minY, "the Account screen runs under the tab bar")
        assertStaysPut(accountTitle, in: app, "the Account screen scrolls")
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

    /// The day and the hour are pinned by the launch arguments, so every
    /// total is fixed. The 24 hours are the Now screen's: the dial's seven
    /// counts.
    @MainActor
    func testUsageTotalsForEachPeriod() {
        continueAfterFailure = false
        let app = launchApp()
        element("tab.usage", in: app).tap()

        // The screen opens on 7 days.
        let week = element("usage.period.7", in: app)
        XCTAssertTrue(week.waitForExistence(timeout: 5))
        XCTAssertTrue(week.isSelected)
        assertRows(in: app, read: ["3,123", "740", "277", "53", "12", "17", "72"], over: "the last 7 days")
        assertValue("Claude Code 58 percent, Codex 29 percent, Grok Build 13 percent", of: tools(in: app))

        let day = element("usage.period.24", in: app)
        day.tap()
        XCTAssertTrue(day.isSelected)
        XCTAssertFalse(week.isSelected)
        assertRows(in: app, read: ["574", "126", "48", "10", "2", "3", "12"], over: "the last 24 hours")
        assertValue("Claude Code 74 percent, Codex 26 percent", of: tools(in: app))

        let month = element("usage.period.31", in: app)
        month.tap()
        XCTAssertTrue(month.isSelected)
        XCTAssertFalse(day.isSelected)
        assertRows(
            in: app,
            read: ["14,226", "3,064", "1,207", "235", "49", "76", "291"],
            over: "the last 31 days"
        )
        assertValue("Claude Code 52 percent, Codex 33 percent, Grok Build 15 percent", of: tools(in: app))

        // The plan does not depend on the period. The pinned day is
        // December 30: past the 14th, so the plan renews next month.
        XCTAssertTrue(app.staticTexts["Renews January 14"].exists)
        assertValue("4 of 100", of: labelled("Agents", in: app))
        assertValue("7,480 of 10,000", of: labelled("Atlas's memories", in: app))
        assertValue("1,206 of 10,000", of: labelled("Atlas's facts", in: app))
        assertValue("61 of 100", of: labelled("Atlas's secrets", in: app))
    }

    /// The agent chosen on one screen is the agent on the other.
    @MainActor
    func testUsageFollowsTheAgent() {
        continueAfterFailure = false
        let app = launchApp()
        element("tab.usage", in: app).tap()

        let menu = element("usage.agentMenu", in: app)
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        assertValue("Atlas", of: menu)
        assertValue("3,123 in the last 7 days", of: element("usage.row.ops", in: app))

        menu.tap()
        let juno = app.buttons["Juno"]
        XCTAssertTrue(juno.waitForExistence(timeout: 5))
        juno.tap()

        assertValue("Juno", of: menu)
        assertRows(in: app, read: ["2,215", "471", "208", "43", "22", "43", "99"], over: "the last 7 days")
        assertValue("3,912 of 10,000", of: labelled("Juno's memories", in: app))
        assertValue("Codex 71 percent, Claude Code 29 percent", of: tools(in: app))

        element("tab.now", in: app).tap()
        let name = app.staticTexts["now.agentName"]
        XCTAssertTrue(name.waitForExistence(timeout: 5))
        XCTAssertEqual(name.label, "Juno")
        XCTAssertTrue(app.buttons["Juno"].isSelected)
        XCTAssertFalse(app.buttons["Atlas"].isSelected)
    }

    /// The Hub screen opens on the local hub, which shows its parts and what
    /// it holds. Of a managed hub, which is shared, it shows only how it is
    /// and this account's part. An agent at the hub opens on the Now screen.
    @MainActor
    func testHubShowsBothKinds() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoTab", "hub"])

        let menu = element("hub.menu", in: app)
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        assertValue("Studio Mac", of: menu)
        let name = element("hub.name", in: app)
        XCTAssertTrue(name.label.contains("Studio Mac"), name.label)
        XCTAssertTrue(name.label.contains("Local hub"), name.label)
        let health = element("hub.health", in: app)
        for part in ["Server", "Worker", "Database"] {
            XCTAssertTrue(health.label.contains(part), health.label)
        }
        XCTAssertTrue(app.staticTexts["4 agents"].exists)
        // What the four agents hold together.
        assertValue("17,761 memories · 4,544 facts", of: labelled("Holds", in: app))
        assertValue("stays on Studio Mac", of: labelled("Your data", in: app))
        assertValue("Dec 27, on the same disk", of: labelled("Last checkpoint", in: app))

        menu.tap()
        let managed = app.buttons["New York"]
        XCTAssertTrue(managed.waitForExistence(timeout: 5))
        managed.tap()
        assertValue("New York", of: menu)
        assertValue("in New York, US East", of: labelled("Your data", in: app))
        assertValue("anywhere, signed in", of: labelled("Reached from", in: app))
        assertValue("17,761 memories · 4,544 facts", of: labelled("Holds", in: app))
        XCTAssertTrue(name.label.contains("Managed hub"), name.label)
        XCTAssertTrue(health.label.contains("Reachable"), health.label)
        XCTAssertFalse(health.label.contains("Database"), "a shared hub shows its parts: \(health.label)")
        XCTAssertTrue(app.staticTexts["Professional plan"].exists)
        XCTAssertFalse(labelled("Last checkpoint", in: app).exists)

        for (agent, title, state) in [
            ("atlas", "Atlas", "Working now, Claude Code"),
            ("juno", "Juno", "Working now, Codex"),
            ("pike", "Pike", "Idle, Grok Build"),
            ("wren", "Wren", "Idle, Claude Code"),
        ] {
            let spoke = element("hub.agent.\(agent)", in: app)
            XCTAssertEqual(spoke.elementType, .button)
            XCTAssertEqual(spoke.label, title)
            assertValue(state, of: spoke)
            XCTAssertGreaterThanOrEqual(spoke.frame.width, 43.5, "\(title) is a small target")
        }
        element("hub.agent.wren", in: app).tap()
        let shown = app.staticTexts["now.agentName"]
        XCTAssertTrue(shown.waitForExistence(timeout: 5))
        XCTAssertEqual(shown.label, "Wren")

        // The hub chosen is still the one shown after another screen.
        element("tab.hub", in: app).tap()
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        assertValue("New York", of: menu)
    }

    /// The Avatar screen opens on today. A version's picture and a finger on
    /// the ring both lead back to what the avatar was.
    @MainActor
    func testAvatarGoesBackInTime() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoTab", "avatar"])

        let stage = element("avatar.stage", in: app)
        XCTAssertTrue(stage.waitForExistence(timeout: 5))
        XCTAssertEqual(stage.label, "Atlas's avatar")
        assertValue("Version 5 of 5, since December 16", of: stage)
        let day = element("avatar.day", in: app)
        XCTAssertTrue(day.label.contains("Today"), day.label)
        let card = element("avatar.version", in: app)
        XCTAssertTrue(card.label.contains("Silver brows"), card.label)
        XCTAssertTrue(card.label.contains("Experience changed"), card.label)
        XCTAssertFalse(card.label.contains("New to everything"), "the card reads out another version")

        let first = element("avatar.version.1", in: app)
        XCTAssertEqual(first.label, "Version 1, July 26")
        first.tap()
        assertValue("Version 1 of 5, since July 26", of: stage)
        XCTAssertTrue(first.isSelected)
        XCTAssertFalse(element("avatar.version.5", in: app).isSelected)
        XCTAssertTrue(day.label.contains("Jul 26, 2026"), day.label)
        XCTAssertTrue(card.label.contains("New to everything"), card.label)
        XCTAssertTrue(card.label.contains("First portrait"), card.label)

        // From the right of the ring, a quarter of the life, down to its
        // foot, which is half of it.
        let radius = min(stage.frame.width, stage.frame.height) / 2 * 0.962
        let center = stage.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5))
        let right = center.withOffset(CGVector(dx: radius, dy: 0))
        let foot = center.withOffset(CGVector(dx: 0, dy: radius))
        right.press(forDuration: 0.1, thenDragTo: foot)
        assertValue("Version 3 of 5, since September 18", of: stage)
        XCTAssertFalse(day.label.contains("Today"), day.label)
    }

    /// The film goes on from one version to the next, holds where it is
    /// stopped, and comes to rest at today.
    @MainActor
    func testAvatarFilm() {
        continueAfterFailure = false
        // A second before the first version gives way to the second. From
        // there the film has more than ten seconds to go.
        var app = launchApp(opening: ["-WSDemoTab", "avatar", "-WSDemoFilm", "0.2"])
        var stage = element("avatar.stage", in: app)
        XCTAssertTrue(stage.waitForExistence(timeout: 5))
        assertValue("Version 1 of 5, since July 26", of: stage)
        var play = element("avatar.play", in: app)
        XCTAssertEqual(play.label, "Play the film")
        play.tap()
        let goesOn = expectation(
            for: NSPredicate(format: "NOT (value BEGINSWITH 'Version 1 ')"), evaluatedWith: stage
        )
        wait(for: [goesOn], timeout: 10)
        XCTAssertEqual(play.label, "Pause")
        play.tap()
        XCTAssertTrue(play.wait(for: \.label, toEqual: "Play the film", timeout: 3))
        // Stopped is stopped: no version stands this long in the film.
        let version = stage.value as? String
        let day = element("avatar.day", in: app).label
        XCTAssertFalse(day.contains("Today"), day)
        XCTAssertFalse(version?.hasPrefix("Version 1 ") ?? true, "the film went back to its start")
        Thread.sleep(forTimeInterval: 3)
        XCTAssertEqual(stage.value as? String, version)
        XCTAssertEqual(element("avatar.day", in: app).label, day)

        // From today the film starts over, and ends at today.
        app = launchApp(opening: ["-WSDemoTab", "avatar", "-WSDemoAgent", "juno"])
        stage = element("avatar.stage", in: app)
        XCTAssertTrue(stage.waitForExistence(timeout: 5))
        assertValue("Version 3 of 3, since December 9", of: stage)
        play = element("avatar.play", in: app)
        play.tap()
        XCTAssertTrue(play.wait(for: \.label, toEqual: "Pause", timeout: 5))
        XCTAssertFalse(element("avatar.day", in: app).label.contains("Today"))
        XCTAssertTrue(play.wait(for: \.label, toEqual: "Play the film", timeout: 25), "the film does not end")
        assertValue("Version 3 of 3, since December 9", of: stage)
        XCTAssertTrue(element("avatar.day", in: app).label.contains("Today"))
    }

    /// The agent chosen on the Avatar screen is the agent on the others.
    @MainActor
    func testAvatarFollowsTheAgent() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoTab", "avatar", "-WSDemoAgent", "juno"])

        let stage = element("avatar.stage", in: app)
        XCTAssertTrue(stage.waitForExistence(timeout: 5))
        XCTAssertEqual(stage.label, "Juno's avatar")
        assertValue("Version 3 of 3, since December 9", of: stage)
        element("avatar.version.1", in: app).tap()
        assertValue("Version 1 of 3, since September 3", of: stage)

        let menu = element("avatar.agentMenu", in: app)
        menu.tap()
        let pike = app.buttons["Pike"]
        XCTAssertTrue(pike.waitForExistence(timeout: 5))
        pike.tap()
        // Another agent's avatar shows today's version, whatever day the
        // last one was held at.
        assertValue("Version 2 of 2, since November 30", of: stage)
        XCTAssertEqual(stage.label, "Pike's avatar")

        element("tab.now", in: app).tap()
        let name = app.staticTexts["now.agentName"]
        XCTAssertTrue(name.waitForExistence(timeout: 5))
        XCTAssertEqual(name.label, "Pike")
    }

    /// The Hub and the Avatar screen can each be left out: the other tabs
    /// close up, and a launch that asks for the one left out opens on Now.
    @MainActor
    func testWithoutAScreen() {
        continueAfterFailure = false
        for (missing, option, other) in [("avatar", "-WSDemoAvatar", "hub"), ("hub", "-WSDemoHub", "avatar")] {
            let app = launchApp(opening: ["-WSDemoTab", missing, option, "0"])

            let now = element("tab.now", in: app)
            XCTAssertTrue(now.waitForExistence(timeout: 5), missing)
            XCTAssertTrue(now.isSelected, missing)
            XCTAssertFalse(element("tab.\(missing)", in: app).exists, missing)
            for tab in ["account", other, "usage"] {
                element("tab.\(tab)", in: app).tap()
                XCTAssertTrue(element("\(tab).title", in: app).waitForExistence(timeout: 5), "\(tab) without \(missing)")
            }
        }
    }

    /// The Account screen says that the data is a sample on this device,
    /// lists every agent with its tool and state, and opens the one tapped
    /// on the Now screen.
    @MainActor
    func testAccountListsTheAgents() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoTab", "account"])

        XCTAssertTrue(element("account.title", in: app).waitForExistence(timeout: 5))
        XCTAssertTrue(element("tab.account", in: app).isSelected)
        let home = element("account.dataHome", in: app).label
        let device = UIDevice.current.userInterfaceIdiom == .pad ? "iPad" : "iPhone"
        XCTAssertTrue(home.contains("On this \(device)"), home)
        XCTAssertTrue(home.contains("Sample data"), home)
        XCTAssertTrue(home.contains("No account is connected yet"), home)

        XCTAssertTrue(app.staticTexts["4 of 100 on the Professional plan"].exists)
        for (agent, name, state) in [
            ("atlas", "Atlas", "Working now, Claude Code"),
            ("juno", "Juno", "Working now, Codex"),
            ("pike", "Pike", "Idle, Grok Build"),
            ("wren", "Wren", "Idle, Claude Code"),
        ] {
            let row = element("account.agent.\(agent)", in: app)
            XCTAssertEqual(row.elementType, .button)
            XCTAssertEqual(row.label, name)
            assertValue(state, of: row)
        }

        element("account.agent.juno", in: app).tap()
        let name = app.staticTexts["now.agentName"]
        XCTAssertTrue(name.waitForExistence(timeout: 5))
        XCTAssertEqual(name.label, "Juno")
        XCTAssertTrue(element("tab.now", in: app).isSelected)
    }

    /// The pages about the app are links a finger reaches. The test does not
    /// follow them: they leave the app for the browser and the network.
    @MainActor
    func testAccountLinksToThePages() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoTab", "account"])

        XCTAssertTrue(element("account.title", in: app).waitForExistence(timeout: 5))
        let window = app.windows.firstMatch.frame
        for (page, title, address) in [
            ("privacy", "Privacy policy", "https://self.witwave.ai/legal/privacy"),
            ("terms", "Terms of service", "https://self.witwave.ai/legal/terms"),
            ("documentation", "Documentation", "https://github.com/witwave-ai/witself/tree/main/docs"),
        ] {
            let link = element("account.page.\(page)", in: app)
            XCTAssertTrue(link.exists, page)
            XCTAssertTrue([.link, .button].contains(link.elementType), "\(title) cannot be tapped")
            XCTAssertEqual(link.label, title)
            XCTAssertEqual(link.value as? String, address)
            XCTAssertGreaterThanOrEqual(link.frame.height, 43.5, "\(title) is a small target")
            reach(link, in: app, window: window)
        }
    }

    /// The launch arguments the screenshots are taken with open the screen
    /// and the period they name.
    @MainActor
    func testLaunchArgumentsOpenUsage() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoTab", "usage", "-WSDemoPeriod", "31"])

        XCTAssertTrue(element("usage.title", in: app).waitForExistence(timeout: 5))
        XCTAssertTrue(element("tab.usage", in: app).isSelected)
        XCTAssertFalse(element("tab.now", in: app).isSelected)
        XCTAssertTrue(element("usage.period.31", in: app).isSelected)
        assertValue("14,226 in the last 31 days", of: element("usage.row.ops", in: app))
    }

    /// An hour beyond the clock's 24 is the hour of the day it comes to, and
    /// a number no clock has does no harm.
    @MainActor
    func testHoursBeyondTheClock() {
        continueAfterFailure = false

        // 09:30 a day later, and a day earlier. At 09:30 the week reads
        // 2,785 operations; at the hour every launch names first, 3,123.
        for hour in ["33.5", "-14.5"] {
            let app = launchApp(opening: ["-WSDemoHour", hour, "-WSDemoTab", "usage"])
            XCTAssertTrue(element("usage.title", in: app).waitForExistence(timeout: 5), hour)
            assertValue("2,785 in the last 7 days", of: element("usage.row.ops", in: app))
        }

        for hour in ["-1e-16", "3e100", "7e25"] {
            let app = launchApp(opening: ["-WSDemoHour", hour, "-WSDemoTab", "usage"])
            XCTAssertTrue(element("usage.row.ops", in: app).waitForExistence(timeout: 5), hour)
            element("tab.now", in: app).tap()
            XCTAssertTrue(dial(in: app).waitForExistence(timeout: 5), hour)
        }
    }

    /// A date the calendar does not have is passed over: the day stays the
    /// one every launch names first.
    @MainActor
    func testDatesTheCalendarLacks() {
        continueAfterFailure = false

        for date in ["2026-02-30", "2026-13-01", "2026-9223372036854775807-1"] {
            let app = launchApp(opening: ["-WSDemoDate", date, "-WSDemoTab", "usage"])
            XCTAssertTrue(element("usage.title", in: app).waitForExistence(timeout: 5), date)
            assertValue("3,123 in the last 7 days", of: element("usage.row.ops", in: app))
        }
    }

    /// Yesterday is drawn as the day it is: on a Monday the week holds a
    /// quiet Sunday.
    @MainActor
    func testYesterdayAtTheWeekend() {
        continueAfterFailure = false
        let app = launchApp(opening: ["-WSDemoDate", "2026-12-28", "-WSDemoTab", "usage"])

        XCTAssertTrue(element("usage.title", in: app).waitForExistence(timeout: 5))
        assertRows(in: app, read: ["3,117", "684", "260", "51", "11", "17", "64"], over: "the last 7 days")
    }

    // MARK: Helpers

    /// Launches in US English at the standard text size, whatever the
    /// device is set to, on the sample day 2026-12-30, a Wednesday, with the
    /// clock pinned to 16:12. Where `extra` names an option again, it
    /// counts.
    @MainActor
    private func launchApp(still: Bool = true, opening extra: [String] = []) -> XCUIApplication {
        let app = XCUIApplication()
        app.launchArguments += ["-AppleLanguages", "(en)", "-AppleLocale", "en_US"]
        app.launchArguments += ["-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryL"]
        app.launchArguments += ["-WSDemoHour", "16.2", "-WSDemoDate", "2026-12-30"]
        if still {
            app.launchArguments += ["-WSDemoStill", "1"]
        }
        app.launchArguments += extra
        app.launch()
        XCTAssertTrue(app.wait(for: .runningForeground, timeout: 10))
        return app
    }

    @MainActor
    private func dial(in app: XCUIApplication) -> XCUIElement {
        element("now.dial", in: app)
    }

    /// The card of the AI tools the entries came from.
    @MainActor
    private func tools(in app: XCUIApplication) -> XCUIElement {
        element("usage.tools", in: app)
    }

    /// The element with an identifier, whatever kind of element it is.
    @MainActor
    private func element(_ identifier: String, in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: identifier).firstMatch
    }

    /// The element with a label, whatever kind of element it is.
    @MainActor
    private func labelled(_ label: String, in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label == %@", label)).firstMatch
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

    /// The element at the foot of a screen can be seen whole: at once, or on
    /// a short screen by scrolling down to it. Scrolls back up afterwards.
    @MainActor
    private func reach(
        _ element: XCUIElement,
        in app: XCUIApplication,
        window: CGRect,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        var swipes = 0
        while !(element.isHittable && window.contains(element.frame)), swipes < 4 {
            app.swipeUp()
            swipes += 1
        }
        assertOnScreen(element, in: window, file: file, line: line)
        for _ in 0..<swipes {
            app.swipeDown()
        }
    }

    /// A swipe up leaves the element where it is: the screen it is on has
    /// nothing to scroll to.
    @MainActor
    private func assertStaysPut(
        _ element: XCUIElement,
        in app: XCUIApplication,
        _ message: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let before = element.frame
        app.swipeUp()
        XCTAssertEqual(element.frame.minY, before.minY, accuracy: 0.5, message, file: file, line: line)
    }

    /// The element comes to read `expected`: a change of period or of agent
    /// is animated.
    @MainActor
    private func assertValue(
        _ expected: String,
        of element: XCUIElement,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let reads = { element.exists && (element.value as? String) == expected }
        // An expectation is first looked at after a second: look now.
        guard !reads() else { return }
        let waited = XCTNSPredicateExpectation(predicate: NSPredicate { _, _ in reads() }, object: nil)
        guard XCTWaiter.wait(for: [waited], timeout: 5) != .completed else { return }
        let found = element.exists ? String(describing: element.value) : "nothing: it is missing"
        XCTFail("expected \(expected), found \(found)", file: file, line: line)
    }

    /// The seven rows of the activity card read these totals, in the order
    /// of the kinds.
    @MainActor
    private func assertRows(
        in app: XCUIApplication,
        read totals: [String],
        over period: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        XCTAssertEqual(totals.count, Self.kinds.count, file: file, line: line)
        for (kind, total) in zip(Self.kinds, totals) {
            assertValue("\(total) in \(period)", of: element("usage.row.\(kind)", in: app), file: file, line: line)
        }
    }
}
