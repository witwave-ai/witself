"""Offline release checks. Run /usr/bin/python3 -B -m unittest from ci_scripts."""

import os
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


class CandidateTests(unittest.TestCase):
    """check_candidate against Git itself: an upstream repository and a checkout cloned from it.

    Upstream main's own line of commits is c1, c2, c3, m4, c5, where m4 merges the commit side.
    The first beta's tag is on c2 and is a plain tag. The second is on c3 and is annotated.
    """

    NEXT = "witself-ios-0.1.0-beta.5"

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
        release.check_candidate(tag, self.git(self.checkout, "rev-parse", "HEAD"))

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
        self.refused("already exists", self.c5, "witself-ios-0.1.0-beta.4")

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
        self.refused("already exists", self.c5, "witself-ios-0.1.0-beta.3")
        self.refused("already exists", self.c5, "witself-ios-0.1.0-beta.4")

    def test_a_clean_checkout(self):
        self.check(self.c5)
        (self.checkout / "apps/apple/untracked").write_text("new\n")
        self.refused("clean", self.c5)
        (self.checkout / "apps/apple/untracked").unlink()
        (self.checkout / "apps/apple/c1").write_text("changed\n")
        with self.assertRaisesRegex(ValueError, "clean"):
            release.check_candidate(self.NEXT, self.c5)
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
        self.git(self.upstream, "tag", "-a", "-m", "the third beta", "witself-ios-0.1.0-beta.5", c6)
        self.assertNotIn("witself-ios-0.1.0-beta.5", self.git(self.checkout, "tag", "--list"))
        self.refused("does not contain witself-ios-0.1.0-beta.5", self.c5, "witself-ios-0.1.0-beta.6")
        self.check(c6, "witself-ios-0.1.0-beta.6")
        # So does one on a commit this checkout cannot see: nothing proves HEAD holds it.
        self.git(self.upstream, "switch", "--quiet", "-c", "elsewhere", self.c1)
        elsewhere = self.commit(self.upstream, "elsewhere")
        self.git(self.upstream, "tag", "-a", "-m", "off main", "witself-ios-0.1.0-beta.7", elsewhere)
        self.git(self.upstream, "switch", "--quiet", "main")
        self.git(self.checkout, "fetch", "--quiet", "--no-tags", "origin", "main")
        self.refused("witself-ios-0.1.0-beta.7 is not in this checkout", c6, "witself-ios-0.1.0-beta.8")

    def test_only_app_tags_and_main_are_read(self):
        # Names that end like main or like an app tag, and the product's own tags, are not betas.
        self.git(self.upstream, "switch", "--quiet", "-c", "other/refs/heads/main", self.c1)
        self.commit(self.upstream, "other")
        self.git(self.upstream, "tag", "other/refs/tags/witself-ios-0.1.0-beta.9")
        self.git(self.upstream, "tag", "v9.9.9")
        self.git(self.upstream, "tag", "witself-android-0.1.0-beta.1")
        self.git(self.upstream, "switch", "--quiet", "main")
        self.check(self.c5)
        self.check(self.m4)


if __name__ == "__main__":
    unittest.main()
