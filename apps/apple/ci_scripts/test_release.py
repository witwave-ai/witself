"""Offline release checks. Run /usr/bin/python3 -B -m unittest from ci_scripts."""

import json
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import release
from release import HQ, WITSELF


TAG = "witself-ios-companion-0.1.0-beta.9"
HQ_TAG = "witself-ios-hq-0.1.0-beta.1"
SHA = "a" * 40
SETTINGS = {"MARKETING_VERSION": "0.1.0", "PRODUCT_BUNDLE_IDENTIFIER": "ai.witwave.witself",
            "TARGETED_DEVICE_FAMILY": "1,2"}
CLOUD = {
    "CI_WORKFLOW": "WitSelf TestFlight", "CI_BUNDLE_ID": "ai.witwave.witself",
    "CI_PRODUCT_PLATFORM": "iOS", "CI_XCODE_SCHEME": "WitSelf", "CI_BUILD_NUMBER": "12",
    "CI_GIT_REF": f"refs/tags/{TAG}", "CI_TAG": TAG, "CI_COMMIT": SHA,
}
HQ_CLOUD = {**CLOUD, "CI_WORKFLOW": "WitSelf HQ TestFlight", "CI_BUNDLE_ID": "ai.witwave.witself.hq",
            "CI_XCODE_SCHEME": "WitSelfHQ", "CI_GIT_REF": f"refs/tags/{HQ_TAG}", "CI_TAG": HQ_TAG}
RUN = {"head_sha": SHA, "head_branch": "main", "event": "push", "status": "completed",
       "conclusion": "success", "id": 123}
JOBS = [{"name": job, "conclusion": "success"} for job in (
    "go", "helm", "release-config", "homebrew-formula", "avatar-renderer-portability (ubuntu-latest)",
    "avatar-renderer-portability (ubuntu-24.04-arm)",
)]
# Two tests read the projects with a Mac's plutil and are skipped where it is missing, as on CI's
# Linux runners. scripts/check-apple.sh, which runs these tests, counts the skipped ones in its
# NOT RUN line and refuses any on a machine with Xcode.
PLUTIL = Path("/usr/bin/plutil").exists()


class ReleaseTests(unittest.TestCase):
    def test_only_matching_mobile_tags(self):
        for app, tag in ((WITSELF, TAG), (HQ, HQ_TAG)):
            self.assertIs(release.app_of(tag), app)
            self.assertEqual(release.check_tag(app, tag, {**SETTINGS, "PRODUCT_BUNDLE_IDENTIFIER": app.bundle}), "0.1.0")
            # WitSelf's first betas were named like witself-ios-0.1.0-beta.8. No new one is.
            for wrong in ("", "v0.1.0", "main", "x" + tag, tag + "-other", tag[:-1] + "0", tag[:-1] + "03",
                          app.tags, app.tags + "hq-0.1.0-beta.1", app.tags + "x-0.1.0-beta.1", tag + "\n",
                          "witself-ios-0.1.0-beta.8", "witself-ios-0.1.0-beta.9", "witself-ios-other-0.1.0-beta.1"):
                with self.subTest(tag=wrong), self.assertRaisesRegex(ValueError, "expected witself-ios"):
                    release.app_of(wrong)
        for field, value, reason in [
            ("MARKETING_VERSION", "1.0.0", "Release version"),
            ("PRODUCT_BUNDLE_IDENTIFIER", "other", "bundle"),
            ("TARGETED_DEVICE_FAMILY", "1", "iPhone and iPad"),
        ]:
            with self.assertRaisesRegex(ValueError, reason):
                release.check_tag(WITSELF, TAG, {**SETTINGS, field: value})
        with self.assertRaisesRegex(ValueError, "bundle"):
            release.check_tag(HQ, HQ_TAG, SETTINGS)
        # The new name goes on from beta.8, the last one with the old name. 1.0.0 starts at 1 again.
        for used in ("1", "8"):
            with self.subTest(used=used), self.assertRaisesRegex(ValueError, "above 8"):
                release.check_tag(WITSELF, f"witself-ios-companion-0.1.0-beta.{used}", SETTINGS)
        for free in ("9", "10"):
            release.check_tag(WITSELF, f"witself-ios-companion-0.1.0-beta.{free}", SETTINGS)
        release.check_tag(WITSELF, "witself-ios-companion-1.0.0-beta.1", {**SETTINGS, "MARKETING_VERSION": "1.0.0"})

    def test_cloud_identity_and_build_counter(self):
        # 0.1.0 (2) of WitSelf was uploaded by hand, and HQ's first Cloud build is not a beta.
        for app, cloud, other, tag, used, free in ((WITSELF, CLOUD, HQ_CLOUD, TAG, "2", "3"),
                                                   (HQ, HQ_CLOUD, CLOUD, HQ_TAG, "1", "2")):
            release.check_cloud(app, cloud, tag, "0.1.0", SHA)
            for field in ("CI_WORKFLOW", "CI_XCODE_SCHEME", "CI_BUNDLE_ID", "CI_PRODUCT_PLATFORM",
                          "CI_GIT_REF", "CI_COMMIT"):
                # Neither app's workflow releases the other app's tag.
                for value in {"other", other[field]} - {cloud[field]}:
                    with self.subTest(field=field, value=value), self.assertRaisesRegex(ValueError, field):
                        release.check_cloud(app, {**cloud, field: value}, tag, "0.1.0", SHA)
            for number in ("1", used, "", "3.1", "-1"):
                with self.subTest(number=number), self.assertRaisesRegex(ValueError, "(Number|number)"):
                    release.check_cloud(app, dict(cloud, CI_BUILD_NUMBER=number), tag, "0.1.0", SHA)
            release.check_cloud(app, dict(cloud, CI_BUILD_NUMBER=free), tag, "0.1.0", SHA)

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

    def test_unreadable_upstream_answers(self):
        main = f"{SHA}\trefs/heads/main"
        for output, reason in [
            ([" M file"], "clean"),
            (["", ""], "upstream main not found"),
            (["", f"{SHA}\trefs/tags/witself-ios-0.1.0-beta.1"], "upstream main not found"),
            (["", "not a ref line"], "unexpected answer"),
            (["", f"{SHA[:39]}\trefs/heads/main"], "unexpected answer"),
            (["", f"{SHA}0\trefs/heads/main"], "unexpected answer"),
            (["", f"{SHA.upper()}\trefs/heads/main"], "unexpected answer"),
            (["", f"{SHA}\t"], "unexpected answer"),
            (["", main + "\n" + main], "unexpected answer"),
            (["", main + f"\n{SHA}\trefs/tags/{TAG}"], "already exists"),
        ]:
            with self.subTest(output=output), patch.object(release, "command", side_effect=output), \
                    patch.object(release, "holds", return_value=True), self.assertRaisesRegex(ValueError, reason):
                release.check_candidate(WITSELF, TAG, SHA)

    @unittest.skipUnless(PLUTIL, "reads the project with a Mac's plutil")
    def test_cloud_prepares_only_the_disposable_project(self):
        for app in (WITSELF, HQ):
            with self.assertRaisesRegex(ValueError, "requires Xcode Cloud"):
                release.prepare_archive(app, CLOUD)
        with tempfile.TemporaryDirectory() as root:
            env = dict(CLOUD, CI_XCODE_CLOUD="TRUE", CI_PRIMARY_REPOSITORY_PATH=root)
            apple = Path(root) / "apps/apple"
            projects = {app: Path(f"{app.name}.xcodeproj/project.pbxproj") for app in (WITSELF, HQ)}
            for app, project in projects.items():
                with self.assertRaisesRegex(ValueError, "wrong Cloud project"):
                    release.prepare_archive(app, env)
                (apple / project.parent).mkdir(parents=True)
                shutil.copyfile(release.APPLE / project, apple / project)
            with patch.object(release, "APPLE", apple):
                for app, other, number in ((WITSELF, HQ, "12"), (HQ, WITSELF, "34")):
                    untouched = (apple / projects[other]).read_bytes()
                    release.prepare_archive(app, {**env, "CI_BUILD_NUMBER": number})
                    self.assertEqual(str(release.app_settings(app)["CURRENT_PROJECT_VERSION"]), number)
                    self.assertEqual(release.app_settings(app)["MARKETING_VERSION"],
                                     SETTINGS["MARKETING_VERSION"])
                    self.assertEqual((apple / projects[other]).read_bytes(), untouched)
                    # Nothing else in the project changes, and both configurations get the number.
                    before = (Path(release.__file__).resolve().parents[1] / projects[app]).read_text().splitlines()
                    after = (apple / projects[app]).read_text().splitlines()
                    self.assertEqual(len(before), len(after))
                    changed = [line.strip() for line, old in zip(after, before) if line != old]
                    self.assertEqual(changed, [f"CURRENT_PROJECT_VERSION = {number};"] * 2)
                (apple / projects[HQ]).write_text("{ objects = { }; }")
                with self.assertRaisesRegex(ValueError, "no build number"):
                    release.prepare_archive(HQ, env)

    def test_both_projects_are_beside_the_hooks(self):
        # Xcode Cloud looks for ci_scripts beside the project it opens, and for a shared scheme in it.
        self.assertEqual({path.name for path in release.APPLE.glob("*.xcodeproj")}, {"WitSelf.xcodeproj", "WitSelfHQ.xcodeproj"})
        for app, tests in ((WITSELF, "WitSelfUITests"), (HQ, "WitSelfHQ/WitSelfHQUITests")):
            self.assertTrue((release.APPLE / f"{app.name}.xcodeproj/xcshareddata/xcschemes/{app.name}.xcscheme").is_file())
            source = (release.APPLE / tests / f"{app.name}UITests.swift").read_text()
            self.assertIn(f"class {app.name}UITests", source)
            self.assertIn("func testLaunchAndLayout()", source)

    def test_archive_metadata(self):
        for app in (WITSELF, HQ):
            with tempfile.TemporaryDirectory() as folder:
                info = Path(folder) / f"Products/Applications/{app.name}.app/Info.plist"
                info.parent.mkdir(parents=True)
                metadata = {"CFBundleIdentifier": app.bundle, "CFBundleShortVersionString": "0.1.0",
                            "CFBundleVersion": "12", "UIDeviceFamily": [1, 2], "ITSAppUsesNonExemptEncryption": False}
                info.write_bytes(plistlib.dumps(metadata, fmt=plistlib.FMT_BINARY))
                release.check_archive(app, folder, "0.1.0", "12")
                for key in metadata:
                    info.write_bytes(plistlib.dumps({**metadata, key: "wrong"}))
                    with self.subTest(key=key), self.assertRaisesRegex(ValueError, key):
                        release.check_archive(app, folder, "0.1.0", "12")

    def test_result_requires_the_named_test_on_this_simulator(self):
        case = {"nodeType": "Test Case", "nodeIdentifier": "WitSelfUITests/testLaunchAndLayout()",
                "result": "Passed"}
        plan = {"result": "Passed", "children": [case]}
        report = {"devices": [{"deviceId": "A", "modelName": "iPad"}], "testNodes": [plan]}
        release.check_result(WITSELF, report, "A")
        with self.assertRaisesRegex(ValueError, "destination"):
            release.check_result(WITSELF, report, "B")
        plan["result"] = "Failed"
        with self.assertRaisesRegex(ValueError, "plan did not pass"):
            release.check_result(WITSELF, report, "A")
        plan["result"] = "Passed"
        for children in ([], [dict(case, result="Skipped")], [dict(case, nodeIdentifier="Other")]):
            plan["children"] = children
            with self.assertRaisesRegex(ValueError, "launch test"):
                release.check_result(WITSELF, report, "A")
        plan["children"] = [case]
        with self.assertRaisesRegex(ValueError, "WitSelfHQ launch test"):
            release.check_result(HQ, report, "A")
        plan["children"] = [dict(case, nodeIdentifier="WitSelfHQUITests/testLaunchAndLayout()")]
        release.check_result(HQ, report, "A")

    def run_main(self, mode, cloud, refusal=None, **env):
        with patch.object(sys, "argv", ["release.py", mode]), patch.dict(os.environ, {**cloud, **env}, clear=True), \
                patch.object(release, "command", return_value=SHA, side_effect=refusal), \
                patch.object(release, "app_settings", side_effect=lambda app: {
                    **SETTINGS, "PRODUCT_BUNDLE_IDENTIFIER": app.bundle}):
            release.main()

    def test_every_archive_is_checked(self):
        for app, cloud in ((WITSELF, CLOUD), (HQ, HQ_CLOUD)):
            with patch.object(release, "check_ci", return_value=1) as main_ci, \
                    patch.object(release, "prepare_archive") as prepare, \
                    patch.object(release, "check_archive") as check:
                self.run_main("cloud", cloud, CI_XCODEBUILD_ACTION="archive")
                main_ci.assert_called_once_with(SHA)
                self.assertIs(prepare.call_args.args[0], app)
                check.assert_not_called()
                self.run_main("archive", cloud, CI_XCODEBUILD_ACTION="archive", CI_ARCHIVE_PATH="/archive")
                check.assert_called_once_with(app, "/archive", "0.1.0", "12")
                main_ci.reset_mock()
                self.run_main("cloud", cloud, CI_XCODEBUILD_ACTION="build-for-testing")
                main_ci.assert_not_called()  # The tests may run while main's CI does; an archive may not.

    def test_every_simulator_result_is_checked(self):
        for app, other, cloud in ((WITSELF, HQ, CLOUD), (HQ, WITSELF, HQ_CLOUD)):
            def report(launch_test):
                case = {"nodeType": "Test Case", "nodeIdentifier": launch_test, "result": "Passed"}
                return json.dumps({"devices": [{"deviceId": "A", "modelName": "iPad"}],
                                   "testNodes": [{"result": "Passed", "children": [case]}]}).encode()

            # A test runner has no tag to go by and no checkout: only the workflow names the app.
            env = {"CI_XCODEBUILD_ACTION": "test-without-building", "CI_RESULT_BUNDLE_PATH": "/result",
                   "CI_TEST_DESTINATION_UDID": "A", "CI_TAG": ""}
            no_checkout = AssertionError("asked Git or the project on a test runner")
            with patch.object(subprocess, "check_output", return_value=report(f"{app.name}UITests/testLaunchAndLayout()")):
                self.run_main("results", cloud, no_checkout, **env)
                self.run_main("cloud", cloud, no_checkout, **env)
            with patch.object(subprocess, "check_output", return_value=report(other.launch_test)):
                with self.assertRaisesRegex(ValueError, f"^{app.name} launch test"):
                    self.run_main("results", cloud, no_checkout, **env)

    @staticmethod
    def hook(name, **env):
        return subprocess.run([str(Path(__file__).with_name(name))], env={"PATH": "/usr/bin:/bin", **env},
                              capture_output=True, text=True)

    def test_executable_hooks(self):
        pre, post = "ci_post_clone.sh", "ci_post_xcodebuild.sh"
        self.assertEqual(self.hook(pre, CI_XCODEBUILD_ACTION="build", CI_WORKFLOW="Onboarding").returncode, 0)
        self.assertNotEqual(self.hook(post, CI_XCODEBUILD_ACTION="build", CI_XCODEBUILD_EXIT_CODE="65").returncode, 0)
        self.assertEqual(self.hook(post, CI_XCODEBUILD_ACTION="build", CI_XCODEBUILD_EXIT_CODE="0").returncode, 0)
        for cloud in (CLOUD, HQ_CLOUD):
            result = self.hook(post, CI_XCODEBUILD_ACTION="test-without-building", CI_XCODEBUILD_EXIT_CODE="0",
                               CI_WORKFLOW=cloud["CI_WORKFLOW"])
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("CI_RESULT_BUNDLE_PATH", result.stderr)  # It looks for the result.

    @unittest.skipUnless(PLUTIL, "reads the project with a Mac's plutil")
    def test_archive_hook_requires_a_release_tag(self):
        result = self.hook("ci_post_clone.sh", CI_XCODEBUILD_ACTION="archive", CI_WORKFLOW="Onboarding")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("expected witself-ios", result.stderr)
        result = self.hook("ci_post_xcodebuild.sh", CI_XCODEBUILD_ACTION="archive", CI_XCODEBUILD_EXIT_CODE="0",
                           CI_WORKFLOW="Onboarding")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("expected witself-ios", result.stderr)
        # A release workflow stops without a tag, and with the other app's.
        for workflow, tag, reason in ((CLOUD["CI_WORKFLOW"], "", "expected witself-ios"),
                                      (HQ_CLOUD["CI_WORKFLOW"], "", "expected witself-ios"),
                                      (CLOUD["CI_WORKFLOW"], HQ_TAG, "unexpected CI_WORKFLOW"),
                                      (HQ_CLOUD["CI_WORKFLOW"], TAG, "unexpected CI_WORKFLOW")):
            with self.subTest(workflow=workflow, tag=tag):
                result = self.hook("ci_post_clone.sh", CI_XCODEBUILD_ACTION="build-for-testing",
                                   CI_WORKFLOW=workflow, CI_TAG=tag)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(reason, result.stderr)


class CandidateTests(unittest.TestCase):
    """check_candidate against Git itself: an upstream repository and a checkout cloned from it.

    Upstream main's own line of commits is c1, c2, c3, m4, c5, where m4 merges the commit side.
    The first beta's tag is on c2 and is a plain tag. The second is on c3 and is annotated.
    Both have the name that WitSelf's tags had at first, as its real first betas do.
    """

    NEXT = "witself-ios-companion-0.1.0-beta.5"

    def git(self, where, *args):
        return subprocess.run(["git", "-C", str(where), *args], check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, where, name):
        (where / "apps/apple" / name).write_text(name + "\n")
        self.git(where, "add", "--all")
        self.git(where, "commit", "--quiet", "-m", name)
        return self.git(where, "rev-parse", "HEAD")

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        root = Path(folder.name).resolve()
        environment = patch.dict(os.environ, {
            "HOME": str(root), "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "Release Test", "GIT_AUTHOR_EMAIL": "release@example.invalid",
            "GIT_COMMITTER_NAME": "Release Test", "GIT_COMMITTER_EMAIL": "release@example.invalid"})
        environment.start()
        self.addCleanup(environment.stop)
        for name in [name for name in os.environ if name.startswith("GIT_") and name not in {
                "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL",
                "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"}]:
            del os.environ[name]  # A hook's or a rebase's own repository must not leak in.
        self.upstream, self.checkout = root / "upstream", root / "checkout"
        (self.upstream / "apps/apple").mkdir(parents=True)
        self.git(self.upstream, "init", "--quiet", "--initial-branch=main")
        self.git(self.upstream, "config", "commit.gpgsign", "false")
        self.git(self.upstream, "config", "tag.gpgsign", "false")
        self.c1 = self.commit(self.upstream, "c1")
        self.c2 = self.commit(self.upstream, "c2")
        self.git(self.upstream, "tag", "witself-ios-0.1.0-beta.3")
        self.c3 = self.commit(self.upstream, "c3")
        self.git(self.upstream, "tag", "-a", "-m", "the second beta", "witself-ios-0.1.0-beta.4")
        self.git(self.upstream, "switch", "--quiet", "-c", "work")
        self.side = self.commit(self.upstream, "side")
        self.git(self.upstream, "switch", "--quiet", "main")
        self.git(self.upstream, "merge", "--quiet", "--no-ff", "-m", "m4", "work")
        self.m4 = self.git(self.upstream, "rev-parse", "HEAD")
        self.c5 = self.commit(self.upstream, "c5")
        self.git(root, "clone", "--quiet", str(self.upstream), str(self.checkout))
        for patched in (patch.object(release, "REMOTE", str(self.upstream)),
                        patch.object(release, "APPLE", self.checkout / "apps/apple")):
            patched.start()
            self.addCleanup(patched.stop)

    def check(self, commit, tag=NEXT):
        self.git(self.checkout, "checkout", "--quiet", "--detach", commit)
        release.check_candidate(release.app_of(tag), tag, self.git(self.checkout, "rev-parse", "HEAD"))

    def refused(self, reason, commit, tag=NEXT):
        with self.assertRaisesRegex(ValueError, reason):
            self.check(commit, tag)

    def test_the_checkout_s_own_remote_is_not_asked(self):
        # The checkout's origin can name any repository. Upstream is the one the script names.
        decoy = self.upstream.parent / "decoy"
        (decoy / "apps/apple").mkdir(parents=True)
        self.git(decoy, "init", "--quiet", "--initial-branch=main")
        self.git(decoy, "config", "commit.gpgsign", "false")
        self.commit(decoy, "elsewhere")
        self.git(self.checkout, "remote", "set-url", "origin", str(decoy))
        self.check(self.c5)
        self.git(self.upstream, "tag", self.NEXT, self.c5)
        self.refused("already exists", self.c5)

    def test_a_commit_of_main_that_holds_every_earlier_beta(self):
        self.assertEqual(self.git(self.upstream, "rev-list", "--first-parent", "main").split(),
                         [self.c5, self.m4, self.c3, self.c2, self.c1])
        self.check(self.c5)  # main's newest commit
        self.check(self.m4)  # an earlier one: main has moved on since
        self.check(self.c3)  # the commit of the newest beta itself
        self.refused("does not contain witself-ios-0.1.0-beta.4", self.c2)
        self.refused("does not contain witself-ios-0.1.0-beta.3", self.c1)

    def test_only_main_s_own_line_of_commits(self):
        # The merged commit is part of main and holds both betas, but main's CI never ran for it.
        self.assertEqual(self.git(self.checkout, "merge-base", self.side, self.c5), self.side)
        self.refused("not a commit of upstream main", self.side)
        self.git(self.checkout, "checkout", "--quiet", "--detach", self.c5)
        self.git(self.checkout, "config", "commit.gpgsign", "false")
        local = self.commit(self.checkout, "not pushed")
        self.refused("not a commit of upstream main", local)

    def test_an_issued_tag_is_never_used_again(self):
        self.git(self.upstream, "tag", self.NEXT, self.c5)
        self.git(self.upstream, "tag", "-a", "-m", "the fourth beta", "witself-ios-companion-0.1.0-beta.6", self.c5)
        self.refused("already exists", self.c5)
        self.refused("already exists", self.c5, "witself-ios-companion-0.1.0-beta.6")
        self.check(self.c5, "witself-ios-companion-0.1.0-beta.50")

    def test_a_clean_checkout(self):
        self.check(self.c5)
        (self.checkout / "apps/apple/untracked").write_text("new\n")
        self.refused("clean", self.c5)
        (self.checkout / "apps/apple/untracked").unlink()
        (self.checkout / "apps/apple/c1").write_text("changed\n")
        with self.assertRaisesRegex(ValueError, "clean"):
            release.check_candidate(WITSELF, self.NEXT, self.c5)
        self.git(self.checkout, "checkout", "--quiet", "--", "apps/apple/c1")
        self.check(self.c5)

    def test_upstream_is_read_and_this_checkout_must_hold_it(self):
        c6 = self.commit(self.upstream, "c6")
        self.refused("upstream main is not in this checkout", self.c5)
        self.git(self.checkout, "fetch", "--quiet", "--no-tags", "origin", "main")
        self.check(self.c5)
        self.check(c6)
        # A beta that upstream issued after this checkout was made counts as well. Its tag is
        # annotated and was not fetched: the commit it names is what has to be here.
        self.git(self.upstream, "tag", "-a", "-m", "the third beta", self.NEXT, c6)
        self.assertNotIn(self.NEXT, self.git(self.checkout, "tag", "--list"))
        self.refused(f"does not contain {self.NEXT}", self.c5, "witself-ios-companion-0.1.0-beta.6")
        self.check(c6, "witself-ios-companion-0.1.0-beta.6")
        # So does one on a commit this checkout cannot see: nothing proves HEAD holds it.
        self.git(self.upstream, "switch", "--quiet", "-c", "elsewhere", self.c1)
        elsewhere = self.commit(self.upstream, "elsewhere")
        self.git(self.upstream, "tag", "-a", "-m", "off main", "witself-ios-companion-0.1.0-beta.7", elsewhere)
        self.git(self.upstream, "switch", "--quiet", "main")
        self.git(self.checkout, "fetch", "--quiet", "--no-tags", "origin", "main")
        self.refused("witself-ios-companion-0.1.0-beta.7 is not in this checkout", c6, "witself-ios-companion-0.1.0-beta.8")

    def test_only_app_tags_and_main_are_read(self):
        # Names that end like main or like an app tag, and the product's own tags, are not betas.
        self.git(self.upstream, "switch", "--quiet", "-c", "other/refs/heads/main", self.c1)
        self.commit(self.upstream, "other")
        self.git(self.upstream, "tag", "other/refs/tags/witself-ios-0.1.0-beta.9")
        self.git(self.upstream, "tag", "other/refs/tags/witself-ios-companion-0.1.0-beta.9")
        self.git(self.upstream, "tag", "v9.9.9")
        self.git(self.upstream, "tag", "witself-android-0.1.0-beta.1")
        self.git(self.upstream, "switch", "--quiet", "main")
        self.check(self.c5)
        self.check(self.m4)

    def test_each_app_counts_its_own_betas(self):
        # Neither app's beta holds the other app back, nor takes a sequence number from it.
        first, second = "witself-ios-hq-0.1.0-beta.1", "witself-ios-hq-0.1.0-beta.2"
        self.check(self.c1, first)  # although WitSelf has betas on later commits
        self.git(self.upstream, "tag", first, self.c5)
        self.check(self.c3)
        self.refused("already exists", self.c5, first)
        self.refused("does not contain witself-ios-hq-0.1.0-beta.1", self.m4, second)
        self.check(self.c5, second)


if __name__ == "__main__":
    unittest.main()
