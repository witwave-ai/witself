import XCTest

final class WitSelfUITests: XCTestCase {
    @MainActor
    func testLaunchAndLayout() {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launch()
        XCTAssertTrue(app.wait(for: .runningForeground, timeout: 10))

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
            for label in [title, version] {
                XCTAssertTrue(label.isHittable, "\(label.label) is obscured")
                XCTAssertTrue(window.contains(label.frame), "\(label.label) extends outside \(window)")
            }
            XCTAssertLessThan(title.frame.maxY, version.frame.minY)
        }
    }
}
