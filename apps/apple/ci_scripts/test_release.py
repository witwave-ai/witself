"""Offline release checks. Run /usr/bin/python3 -B -m unittest from ci_scripts."""

from pathlib import Path
import plistlib
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import release


TAG = "witself-ios-0.1.0-beta.3"
SHA = "a" * 40
SETTINGS = {"MARKETING_VERSION": "0.1.0", "PRODUCT_BUNDLE_IDENTIFIER": "ai.witwave.witself",
            "TARGETED_DEVICE_FAMILY": "1,2"}
CLOUD = {
    "CI_WORKFLOW": "WitSelf TestFlight", "CI_BUNDLE_ID": "ai.witwave.witself",
    "CI_PRODUCT_PLATFORM": "iOS", "CI_XCODE_SCHEME": "WitSelf", "CI_BUILD_NUMBER": "12",
    "CI_GIT_REF": f"refs/tags/{TAG}", "CI_TAG": TAG, "CI_COMMIT": SHA,
}
RUN = {"head_sha": SHA, "head_branch": "main", "event": "push", "status": "completed",
       "conclusion": "success", "id": 123}
JOBS = [{"name": job, "conclusion": "success"} for job in (
    "go", "helm", "release-config", "homebrew-formula", "avatar-renderer-portability (ubuntu-latest)",
    "avatar-renderer-portability (ubuntu-24.04-arm)",
)]
# Two tests drive a Mac's own tools and are skipped where the tool is missing, as on CI's Linux
# runners. scripts/check-apple.sh, which runs these tests, counts the skipped ones in its NOT RUN
# line and refuses any on a machine with Xcode. By hand, set DEVELOPER_DIR to an Xcode first.
PLUTIL = Path("/usr/bin/plutil").exists()
AGVTOOL = PLUTIL and subprocess.run(["/usr/bin/xcrun", "--find", "agvtool"], capture_output=True).returncode == 0


class ReleaseTests(unittest.TestCase):
    def test_only_matching_mobile_tags(self):
        self.assertEqual(release.check_tag(TAG, SETTINGS), "0.1.0")
        for tag in ("", "v0.1.0", "main", TAG + "-other", TAG[:-1] + "0", TAG[:-1] + "03"):
            with self.subTest(tag=tag), self.assertRaisesRegex(ValueError, "expected witself-ios"):
                release.check_tag(tag, SETTINGS)
        for field, value, reason in [
            ("MARKETING_VERSION", "1.0.0", "Release version"),
            ("PRODUCT_BUNDLE_IDENTIFIER", "other", "bundle"),
            ("TARGETED_DEVICE_FAMILY", "1", "iPhone and iPad"),
        ]:
            with self.assertRaisesRegex(ValueError, reason):
                release.check_tag(TAG, {**SETTINGS, field: value})

    def test_cloud_identity_and_build_counter(self):
        release.check_cloud(CLOUD, TAG, "0.1.0", SHA)
        for field in ("CI_WORKFLOW", "CI_XCODE_SCHEME", "CI_BUNDLE_ID", "CI_PRODUCT_PLATFORM",
                      "CI_GIT_REF", "CI_COMMIT"):
            with self.subTest(field=field), self.assertRaisesRegex(ValueError, field):
                release.check_cloud({**CLOUD, field: "other"}, TAG, "0.1.0", SHA)
        for number in ("1", "2", "", "3.1", "-1"):
            with self.subTest(number=number), self.assertRaisesRegex(ValueError, "(Number|number)"):
                release.check_cloud(dict(CLOUD, CI_BUILD_NUMBER=number), TAG, "0.1.0", SHA)

    def test_exact_green_main_push(self):
        def check(run=RUN, jobs=JOBS, extra=0):
            page = {"jobs": jobs, "total_count": len(jobs) + extra}
            with patch.object(release, "github", side_effect=[{"workflow_runs": [run]}, page]):
                return release.check_ci(SHA)

        self.assertEqual(check(), 123)
        with self.assertRaisesRegex(ValueError, "incomplete job list"):
            check(extra=1)
        for change in ({"head_sha": "b" * 40}, {"head_branch": "feature"}, {"event": "pull_request"},
                       {"status": "in_progress"}, {"conclusion": "failure"}):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, "main"):
                check({**RUN, **change})
        for jobs in (JOBS[1:], JOBS + [JOBS[0]], [dict(JOBS[0], conclusion="skipped")] + JOBS[1:]):
            with self.assertRaisesRegex(ValueError, "required job go"):
                check(jobs=jobs)
        with patch.object(release, "github", return_value={"workflow_runs": []}):
            with self.assertRaisesRegex(ValueError, "no main push"):
                release.check_ci(SHA)

    def test_clean_current_main_and_unused_tag(self):
        main = f"{SHA}\trefs/heads/main"
        with patch.object(release, "command", side_effect=["", main]):
            release.check_candidate(TAG, SHA)
        for output, reason in [([" M file"], "clean"), (["", ""], "upstream main"),
                               (["", main + f"\n{SHA}\trefs/tags/{TAG}"], "already exists")]:
            with patch.object(release, "command", side_effect=output), self.assertRaisesRegex(ValueError, reason):
                release.check_candidate(TAG, SHA)

    @unittest.skipUnless(AGVTOOL, "sets the build number with Xcode's agvtool")
    def test_cloud_prepares_only_the_disposable_project(self):
        with self.assertRaisesRegex(ValueError, "requires Xcode Cloud"):
            release.prepare_archive(CLOUD)
        with tempfile.TemporaryDirectory() as root:
            env = dict(CLOUD, CI_XCODE_CLOUD="TRUE", CI_PRIMARY_REPOSITORY_PATH=root)
            with self.assertRaisesRegex(ValueError, "wrong Cloud project"):
                release.prepare_archive(env)
            apple = Path(root) / "apps/apple"
            project = Path("WitSelf.xcodeproj/project.pbxproj")
            (apple / project.parent).mkdir(parents=True)
            shutil.copyfile(release.APPLE / project, apple / project)
            with patch.object(release, "APPLE", apple):
                release.prepare_archive(env)
                self.assertEqual(str(release.app_settings()["CURRENT_PROJECT_VERSION"]), "12")
                self.assertEqual(release.app_settings()["MARKETING_VERSION"], SETTINGS["MARKETING_VERSION"])
                (apple / "Other.xcodeproj").mkdir()
                with self.assertRaisesRegex(ValueError, "single WitSelf project"):
                    release.prepare_archive(env)

    def test_archive_metadata(self):
        with tempfile.TemporaryDirectory() as folder:
            info = Path(folder) / "Products/Applications/WitSelf.app/Info.plist"
            info.parent.mkdir(parents=True)
            metadata = {"CFBundleIdentifier": "ai.witwave.witself", "CFBundleShortVersionString": "0.1.0",
                        "CFBundleVersion": "12", "UIDeviceFamily": [1, 2], "ITSAppUsesNonExemptEncryption": False}
            info.write_bytes(plistlib.dumps(metadata, fmt=plistlib.FMT_BINARY))
            release.check_archive(folder, "0.1.0", "12")
            for key in metadata:
                info.write_bytes(plistlib.dumps({**metadata, key: "wrong"}))
                with self.subTest(key=key), self.assertRaisesRegex(ValueError, key):
                    release.check_archive(folder, "0.1.0", "12")

    def test_result_requires_the_named_test_on_this_simulator(self):
        case = {"nodeType": "Test Case", "nodeIdentifier": "WitSelfUITests/testLaunchAndLayout()",
                "result": "Passed"}
        plan = {"result": "Passed", "children": [case]}
        report = {"devices": [{"deviceId": "A", "modelName": "iPad"}], "testNodes": [plan]}
        release.check_result(report, "A")
        with self.assertRaisesRegex(ValueError, "destination"):
            release.check_result(report, "B")
        plan["result"] = "Failed"
        with self.assertRaisesRegex(ValueError, "plan did not pass"):
            release.check_result(report, "A")
        plan["result"] = "Passed"
        for children in ([], [dict(case, result="Skipped")], [dict(case, nodeIdentifier="Other")]):
            plan["children"] = children
            with self.assertRaisesRegex(ValueError, "launch test"):
                release.check_result(report, "A")

    @staticmethod
    def hook(name, **env):
        return subprocess.run([str(Path(__file__).with_name(name))], env={"PATH": "/usr/bin:/bin", **env},
                              capture_output=True, text=True)

    def test_executable_hooks(self):
        pre, post = "ci_post_clone.sh", "ci_post_xcodebuild.sh"
        self.assertEqual(self.hook(pre, CI_XCODEBUILD_ACTION="build", CI_WORKFLOW="Onboarding").returncode, 0)
        self.assertNotEqual(self.hook(post, CI_XCODEBUILD_ACTION="build", CI_XCODEBUILD_EXIT_CODE="65").returncode, 0)
        self.assertEqual(self.hook(post, CI_XCODEBUILD_ACTION="build", CI_XCODEBUILD_EXIT_CODE="0").returncode, 0)

    @unittest.skipUnless(PLUTIL, "reads the project with a Mac's plutil")
    def test_archive_hook_requires_a_release_tag(self):
        result = self.hook("ci_post_clone.sh", CI_XCODEBUILD_ACTION="archive", CI_WORKFLOW="Onboarding")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("expected witself-ios", result.stderr)
