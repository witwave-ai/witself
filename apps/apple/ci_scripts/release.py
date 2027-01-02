"""Release preflight and Xcode Cloud hooks of the two apps, WitSelf and WitSelf HQ."""

import argparse
from dataclasses import dataclass
import json
import os
from pathlib import Path
import plistlib
import re
import subprocess
import sys

APPLE = Path(__file__).resolve().parents[1]
if "CI_PRIMARY_REPOSITORY_PATH" in os.environ:
    APPLE = Path(os.environ["CI_PRIMARY_REPOSITORY_PATH"]) / "apps/apple"
REPO = "witwave-ai/witself"
REMOTE = f"https://github.com/{REPO}.git"
MAIN = "refs/heads/main"
TAGS = "refs/tags/"
BUILD_ACTIONS = {"analyze", "build", "build-for-testing"}
REQUIRED_JOBS = {
    "go", "release-config", "homebrew-formula", "helm",
    "avatar-renderer-portability (ubuntu-latest)",
    "avatar-renderer-portability (ubuntu-24.04-arm)",
}


@dataclass(frozen=True)
class App:
    """One app. Its project in apps/apple, scheme, target and product share one name."""
    name: str
    bundle: str
    workflow: str
    tags: str  # what its beta tags begin with
    uploaded: int  # the highest build number of 0.1.0 that did not come from a beta tag
    old_tags: str = ""  # what the tags of its first betas of 0.1.0 began with; no new one is made
    old_betas: int = 0  # the last sequence they used, which the new name goes on from

    @property
    def launch_test(self):
        return f"{self.name}UITests/testLaunchAndLayout()"


# Xcode Cloud knows one ci_scripts folder in a repository and looks for it beside the project, so
# both projects are in apps/apple and both apps' builds run these files.
# Every app's tags begin with "witself-ios-", which puts them under the same protections on GitHub
# and under the same exceptions in the product's release tooling. The app's own name follows, so no
# tag can be taken for the other app's. WitSelf is the companion app; its tags had no name at first.
WITSELF = App("WitSelf", "ai.witwave.witself", "WitSelf TestFlight", "witself-ios-companion-", 2,
              old_tags="witself-ios-0.1.0-beta.", old_betas=8)
HQ = App("WitSelfHQ", "ai.witwave.witself.hq", "WitSelf HQ TestFlight", "witself-ios-hq-", 1)
APPS = (WITSELF, HQ)


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def command(*args):
    return subprocess.check_output(args, cwd=APPLE, text=True).strip()


def holds(*args):
    """Whether Git answers a yes-or-no question with yes. No, and no answer, are both False."""
    return subprocess.run(args, cwd=APPLE, capture_output=True).returncode == 0


def app_settings(app):
    project = json.loads(command("/usr/bin/plutil", "-convert", "json", "-o", "-",
                                 f"{app.name}.xcodeproj/project.pbxproj"))["objects"]
    target, = (x for x in project.values() if x["isa"] == "PBXNativeTarget"
               and x["name"] == app.name and x["productType"] == "com.apple.product-type.application")
    configs = project[target["buildConfigurationList"]]["buildConfigurations"]
    release, = (project[key] for key in configs if project[key]["name"] == "Release")
    return release["buildSettings"]


def app_of(tag):
    app = next((app for app in APPS if tag.startswith(app.tags)), None)
    require(app and re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+-beta\.[1-9][0-9]*", tag[len(app.tags):]),
            "expected witself-ios-companion-X.Y.Z-beta.N or witself-ios-hq-X.Y.Z-beta.N with a positive sequence")
    return app


def check_tag(app, tag, settings):
    version, _, sequence = tag[len(app.tags):].partition("-beta.")  # Already validated by app_of.
    require(version == settings["MARKETING_VERSION"], "tag differs from the Release version")
    require(version != "0.1.0" or int(sequence) > app.old_betas, f"raise the sequence above {app.old_betas}")
    require(settings["PRODUCT_BUNDLE_IDENTIFIER"] == app.bundle, "wrong Release bundle identifier")
    require(settings["TARGETED_DEVICE_FAMILY"] == "1,2", "expected both iPhone and iPad")
    return version


def check_cloud(app, env, tag, version, sha):
    expected = {
        "CI_WORKFLOW": app.workflow, "CI_BUNDLE_ID": app.bundle, "CI_XCODE_SCHEME": app.name,
        "CI_PRODUCT_PLATFORM": "iOS", "CI_COMMIT": sha, "CI_GIT_REF": f"refs/tags/{tag}",
    }
    for key, value in expected.items():
        require(env.get(key) == value, f"missing or unexpected {key}")
    number = env.get("CI_BUILD_NUMBER", "")
    require(re.fullmatch("[1-9][0-9]*", number), "invalid Cloud build number")
    require(version != "0.1.0" or int(number) > app.uploaded, f"raise Next Build Number above {app.uploaded}")


def prepare_archive(app, env):
    # Distribution may stamp an exported copy after the archive hook runs.
    # Use the same number for the archive itself, only in Cloud's checkout.
    require(env.get("CI_XCODE_CLOUD", "").upper() in {"TRUE", "YES", "1"},
            "archive preparation requires Xcode Cloud")
    require((Path(env["CI_PRIMARY_REPOSITORY_PATH"]) / "apps/apple").resolve() == APPLE.resolve(),
            "wrong Cloud project directory")
    # Apple's agvtool refuses a folder with two projects, so this sets what agvtool would set.
    number = env["CI_BUILD_NUMBER"]  # Already validated by check_cloud.
    project = APPLE / f"{app.name}.xcodeproj/project.pbxproj"
    text, count = re.subn(r"(?m)^(\s*CURRENT_PROJECT_VERSION = )[0-9]+;$", rf"\g<1>{number};",
                          project.read_text(encoding="utf-8"))
    require(count, "no build number in the project")
    project.write_text(text, encoding="utf-8")
    require(str(app_settings(app)["CURRENT_PROJECT_VERSION"]) == number,
            "failed to set the archive build number")


def check_archive(app, path, version, number):
    info = Path(path) / f"Products/Applications/{app.name}.app/Info.plist"
    with info.open("rb") as source:
        metadata = plistlib.load(source)
    expected = {
        "CFBundleIdentifier": app.bundle, "CFBundleShortVersionString": version,
        "CFBundleVersion": number, "UIDeviceFamily": [1, 2],
        "ITSAppUsesNonExemptEncryption": False,
    }
    for key, value in expected.items():
        actual = metadata.get(key)
        require(type(actual) is type(value) and actual == value, f"unexpected archive {key}")


def check_result(app, report, udid):
    def nodes(items):
        for item in items:
            yield item
            yield from nodes(item.get("children", []))

    plans = report["testNodes"]
    require(plans and all(plan["result"] == "Passed" for plan in plans), "test plan did not pass")
    devices = report["devices"]
    require(len(devices) == 1 and udid and devices[0]["deviceId"].lower() == udid.lower(),
            "wrong test destination")
    results = [node.get("result") for node in nodes(plans)
               if node.get("nodeType") == "Test Case"
               and node.get("nodeIdentifier") == app.launch_test]
    require(results == ["Passed"], f"{app.name} launch test missing, skipped or unsuccessful")
    print(f"Verified launch test on {devices[0]['modelName']}.")


def github(path):
    # Public, fixed upstream. No credentials or local curl configuration required.
    return json.loads(command("/usr/bin/curl", "-q", "-fsS", "--max-time", "20",
                              f"https://api.github.com/repos/{REPO}/{path}"))


def check_ci(sha):
    # Cloud clones can be shallow. Prove the exact commit had a green main push.
    runs = github(f"actions/workflows/ci.yml/runs?event=push&branch=main&head_sha={sha}&per_page=1")
    require(runs["workflow_runs"], "no main push CI run for this commit")
    run = runs["workflow_runs"][0]
    require(run["head_sha"] == sha and run["head_branch"] == "main" and run["event"] == "push",
            "CI run does not match this main push")
    require(run["status"] == "completed" and run["conclusion"] == "success",
            "main CI is incomplete or unsuccessful")
    page = github(f"actions/runs/{run['id']}/jobs?per_page=100")
    jobs = page["jobs"]
    require(page["total_count"] == len(jobs), "incomplete job list")
    for name in sorted(REQUIRED_JOBS):
        matches = [job for job in jobs if job["name"] == name]
        require(len(matches) == 1 and matches[0]["conclusion"] == "success",
                f"missing or unsuccessful required job {name}")
    return run["id"]


def check_candidate(app, tag, sha):
    require(not command("git", "status", "--porcelain", "--untracked-files=normal"), "use a clean checkout")
    # An annotated tag is listed twice: its own object, then its commit under the name with ^{}.
    beginnings = tuple(TAGS + beginning for beginning in (app.tags, app.old_tags) if beginning)
    listed = command("git", "ls-remote", REMOTE, MAIN, *(beginning + "*" for beginning in beginnings))
    refs = {}
    for line in listed.splitlines():
        name, _, ref = line.partition("\t")
        require(re.fullmatch("[0-9a-f]{40}", name) and ref and ref not in refs, "unexpected answer from upstream")
        refs[ref] = name
    require(MAIN in refs, "upstream main not found")
    require(TAGS + tag not in refs, "tag already exists")
    # A beta may come from an earlier commit of main, since main moves on while the app is
    # checked: but only from main's own line of commits, which are the ones its CI ran for.
    upstream = refs.pop(MAIN)
    require(holds("git", "cat-file", "-e", upstream + "^{commit}"),
            "upstream main is not in this checkout; fetch it first")
    require(sha in command("git", "rev-list", "--first-parent", upstream).split(),
            "HEAD is not a commit of upstream main")
    # A beta never goes backwards: every tag issued for this app so far is part of this one.
    for ref in sorted(name for name in refs if name.startswith(beginnings) and not name.endswith("^{}")):
        earlier = refs.get(ref + "^{}", refs[ref])
        require(holds("git", "cat-file", "-e", earlier + "^{commit}"),
                f"{ref[len(TAGS):]} is not in this checkout; fetch upstream main first")
        require(holds("git", "merge-base", "--is-ancestor", earlier, sha),
                f"HEAD does not contain {ref[len(TAGS):]}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_subparsers(dest="mode", required=True)
    modes.add_parser("preflight", help="check a proposed tag without creating it").add_argument("tag")
    modes.add_parser("cloud", help="validate the checked-out Xcode Cloud tag")
    modes.add_parser("archive", help="verify the resulting Cloud archive")
    modes.add_parser("results", help="require the simulator launch test to have passed")
    args = parser.parse_args()
    action = os.environ.get("CI_XCODEBUILD_ACTION")
    # Test runners receive the compiled products and ci_scripts without a Git checkout.
    if args.mode == "results":
        app = next((app for app in APPS if app.workflow == os.environ["CI_WORKFLOW"]), None)
        if app:
            report = subprocess.check_output(["xcrun", "xcresulttool", "get", "test-results", "tests",
                                              "--path", os.environ["CI_RESULT_BUNDLE_PATH"]])
            check_result(app, json.loads(report), os.environ["CI_TEST_DESTINATION_UDID"])
        return
    if args.mode == "cloud" and action == "test-without-building":
        return
    if args.mode == "cloud" and action in BUILD_ACTIONS:
        # Let a separate onboarding or PR workflow test the app without a release tag.
        releases = {app.workflow for app in APPS}
        if os.environ.get("CI_WORKFLOW") not in releases and not os.environ.get("CI_TAG"):
            return
    sha = command("git", "rev-parse", "--verify", "HEAD")
    tag = args.tag if args.mode == "preflight" else os.environ.get("CI_TAG", "")
    app = app_of(tag)
    version = check_tag(app, tag, app_settings(app))
    if args.mode == "preflight":
        check_candidate(app, tag, sha)
    else:
        check_cloud(app, os.environ, tag, version, sha)
        if args.mode == "archive":
            require(action == "archive", "expected an archive action")
            check_archive(app, os.environ["CI_ARCHIVE_PATH"], version, os.environ["CI_BUILD_NUMBER"])
            print(f"Verified archive for {tag} at {sha}.")
            return
        if action in BUILD_ACTIONS:
            print(f"Verified test inputs for {tag} at {sha}.")
            return
        require(action == "archive", "unexpected CI_XCODEBUILD_ACTION")
    run_id = check_ci(sha)
    if args.mode == "cloud":
        prepare_archive(app, os.environ)
    print(f"Checked {tag} at {sha} against main CI run {run_id}.")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as exc:
        sys.exit(f"App release check stopped: {exc}")
