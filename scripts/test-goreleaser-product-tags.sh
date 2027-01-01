#!/usr/bin/env bash
# Tests scripts/goreleaser-product-tags.sh on scratch repositories, the release workflow's
# use of it, and, where GoReleaser is installed, that GoReleaser builds with the tags it is
# handed. CI runs the GoReleaser rows with the release's pinned version.
set -euo pipefail

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
script="$source_root/scripts/goreleaser-product-tags.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/witself-product-tags.XXXXXX")
work=$(cd "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT

fail() { printf 'goreleaser product tags test: FAIL %s\n' "$1" >&2; exit 1; }

# Every git call below is for a scratch repository made here. A caller's own repository
# settings, as a hook exports them, and its configuration must not reach them.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR
unset GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_TEMPLATE_DIR
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

repo=''
repo_git() { git -C "$repo" "$@"; }
commit() { repo_git commit -q --allow-empty -m "$1"; repo_git rev-parse HEAD; }
annotated() { repo_git tag -a "$1" -m "$1" "$2"; }
plain() { repo_git tag "$1" "$2"; }

# tags_at COMMIT EVENT REF_TYPE REF_NAME: run the script as the workflow does, with COMMIT checked out.
rc=0 out=''
tags_at() {
  repo_git checkout -q --detach "$1"
  rc=0
  out=$(cd "$repo" && bash "$script" "$2" "$3" "$4" 2> "$work/stderr") || rc=$?
}
expect_tags() {
  [ "$rc" -eq 0 ] || fail "$1: exit $rc: $(cat "$work/stderr")"
  [ "$out" = "current=$2"$'\n'"previous=$3" ] || fail "$1: printed [$out]"
}
expect_refusal() {
  [ "$rc" -eq 1 ] || fail "$1: exit $rc, expected 1"
  [ -z "$out" ] || fail "$1: printed [$out] and then failed"
  grep -Fq -- "goreleaser-product-tags: FAIL $2" "$work/stderr" || fail "$1: missing text: $2"
}
# As tags_at, for a run that could go on for ever: it is stopped after 30 s, which no row expects.
tags_at_bounded() {
  local run waited=0
  repo_git checkout -q --detach "$1"
  rc=0
  ( cd "$repo" && exec bash "$script" "$2" "$3" "$4" > "$work/stdout" 2> "$work/stderr" ) &
  run=$!
  while kill -0 "$run" 2>/dev/null; do
    if [ "$waited" -ge 300 ]; then kill -KILL "$run" 2>/dev/null || true; break; fi
    sleep 0.1
    waited=$((waited + 1))
  done
  wait "$run" || rc=$?
  out=$(cat "$work/stdout")
}

# One line of history. The product's tags are of both kinds, as the published ones are:
# annotated, as release-tag.sh makes them, and plain. The app's are plain.
#   c0                    files
#   c1  v1.0.0            annotated
#   c2
#   c3  witself-ios-1.0.0-beta.1
#   c4  v1.0.1            plain, and witself-ios-1.0.0-beta.2
#   c5  v1.0.2-rc.1 (annotated), v2 and vendor-9, none of them a product tag
#   c6  witself-ios-1.0.0-beta.3
#   c7  v1.0.2            plain
repo="$work/repo"
mkdir "$repo"
repo_git init -q --template=
# GoReleaser reads the remote's address, and the release's pinned version stops without one.
# Nothing is fetched from it or sent to it.
repo_git remote add origin https://example.invalid/example/tags-fixture.git
goos=linux goarch=amd64
if command -v go >/dev/null 2>&1; then goos=$(go env GOOS); goarch=$(go env GOARCH); fi
printf 'module example.invalid/tags-fixture\n\ngo 1.21\n' > "$repo/go.mod"
printf 'package main\n\nfunc main() {}\n' > "$repo/main.go"
printf 'dist/\n' > "$repo/.gitignore"
# The release target is named, so GoReleaser does not work it out from the remote; nothing is published.
printf 'version: 2\nproject_name: tags-fixture\nbuilds:\n  - env:\n      - CGO_ENABLED=0\n    goos:\n      - %s\n    goarch:\n      - %s\nrelease:\n  github:\n    owner: example\n    name: tags-fixture\n' \
  "$goos" "$goarch" > "$repo/.goreleaser.yaml"
repo_git add .
repo_git commit -q -m files
c0=$(repo_git rev-parse HEAD)
c1=$(commit one); annotated v1.0.0 "$c1"
commit two >/dev/null
c3=$(commit three); plain witself-ios-1.0.0-beta.1 "$c3"
c4=$(commit four); plain v1.0.1 "$c4"; plain witself-ios-1.0.0-beta.2 "$c4"
c5=$(commit five); annotated v1.0.2-rc.1 "$c5"; plain v2 "$c5"; plain vendor-9 "$c5"
c6=$(commit six); plain witself-ios-1.0.0-beta.3 "$c6"
c7=$(commit seven); plain v1.0.2 "$c7"

CASE='a manual run above an app tag'
tags_at "$c6" workflow_dispatch branch main
expect_tags "$CASE" v1.0.1 v1.0.0

CASE='a manual run on a commit with a product tag and an app tag'
tags_at "$c4" workflow_dispatch branch main
expect_tags "$CASE" v1.0.1 v1.0.0

CASE='a manual run started from a tag takes the nearest product tag, not the ref'
tags_at "$c6" workflow_dispatch tag v1.0.0
expect_tags "$CASE" v1.0.1 v1.0.0

CASE='a release whose commit also carries an app tag'
tags_at "$c4" push tag v1.0.1
expect_tags "$CASE" v1.0.1 v1.0.0

CASE='a release with an app tag and other names since the release before'
tags_at "$c7" push tag v1.0.2
expect_tags "$CASE" v1.0.2 v1.0.1

CASE='a release of a tag that is not on HEAD'
tags_at "$c6" push tag v1.0.1
expect_refusal "$CASE" 'tag v1.0.1 is not on HEAD'

CASE='a release of a tag that is not in the checkout'
tags_at "$c6" push tag v1.0.3
expect_refusal "$CASE" 'tag v1.0.3 is not in this checkout'

for name in v1.0.2-rc.1 v2 vendor-9 witself-ios-1.0.0-beta.3 ''; do
  CASE="a release of a tag that is not a product tag ($name)"
  commit_of=$c5; [ "$name" != witself-ios-1.0.0-beta.3 ] || commit_of=$c6
  tags_at "$commit_of" push tag "$name"
  expect_refusal "$CASE" 'the pushed tag is not a product tag (vX.Y.Z)'
done

CASE='a push that is not for a tag'
tags_at "$c4" push branch v1.0.1
expect_refusal "$CASE" 'a push run must be for a tag'

CASE='an event the release workflow does not have'
tags_at "$c4" pull_request branch main
expect_refusal "$CASE" 'EVENT must be push or workflow_dispatch'

CASE='the first product release has no release before it'
tags_at "$c1" push tag v1.0.0
expect_refusal "$CASE" 'no product tag before v1.0.0'

CASE='a manual run before the first product release'
tags_at "$c0" workflow_dispatch branch main
expect_refusal "$CASE" 'no product tag at or before HEAD'

CASE='a product tag on the first commit of all'
annotated v0.9.0 "$c0"
tags_at "$c0" push tag v0.9.0
expect_refusal "$CASE" 'no commit before tag v0.9.0'
repo_git tag -d v0.9.0 >/dev/null

# A renamed tag: the tag is called v1.0.2-rc1 and the annotated tag inside it v1.0.2-rc.1. git
# prints the inner name and excludes by the outer one, so it cannot be passed over. The script
# must say so and fail, not ask git again for ever.
repo_git tag v1.0.2-rc1 v1.0.2-rc.1
repo_git tag -d v1.0.2-rc.1 >/dev/null
CASE='a release after a renamed tag'
tags_at_bounded "$c7" push tag v1.0.2
expect_refusal "$CASE" 'no product tag before v1.0.2'
grep -Fq 'goreleaser-product-tags: git names a tag v1.0.2-rc.1' "$work/stderr" || fail "$CASE: the renamed tag is not named"
CASE='a manual run after a renamed tag'
tags_at_bounded "$c6" workflow_dispatch branch main
expect_refusal "$CASE" 'no product tag at or before HEAD'
grep -Fq 'goreleaser-product-tags: git names a tag v1.0.2-rc.1' "$work/stderr" || fail "$CASE: the renamed tag is not named"
repo_git tag v1.0.2-rc.1 v1.0.2-rc1
repo_git tag -d v1.0.2-rc1 >/dev/null
CASE='the renamed tag put back'
tags_at "$c7" push tag v1.0.2
expect_tags "$CASE" v1.0.2 v1.0.1

# The release workflow: the tags are named once in each job that builds with the full
# configuration and reach exactly those two builds, and release-tag.sh looks for this script.
python3 - "$source_root" <<'PY'
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
release = (root / ".github/workflows/release.yml").read_text()


def require(condition, message):
    if not condition:
        raise SystemExit("goreleaser product tags test: FAIL " + message)


def job(text, name):
    match = re.search(r"^  " + re.escape(name) + r":\n(.*?)(?=^  [a-z][\w-]*:|\Z)", text, re.M | re.S)
    require(match is not None, "missing job " + name)
    return match[1]


def step(text, name):
    match = re.search(r"^      - name: " + re.escape(name) + r"\n(.*?)(?=^      - |\Z)", text, re.M | re.S)
    require(match is not None, "missing step " + name)
    return match[1]


naming = "Name the product tags for GoReleaser"
naming_body = (
    "        id: product-tags\n"
    "        env:\n"
    "          EVENT_NAME: ${{ github.event_name }}\n"
    "          REF_TYPE: ${{ github.ref_type }}\n"
    "          REF_NAME: ${{ github.ref_name }}\n"
    '        run: bash scripts/goreleaser-product-tags.sh "$EVENT_NAME" "$REF_TYPE" "$REF_NAME" >> "$GITHUB_OUTPUT"\n'
)
handed = (
    "        env:\n"
    "          GORELEASER_CURRENT_TAG: ${{ steps.product-tags.outputs.current }}\n"
    "          GORELEASER_PREVIOUS_TAG: ${{ steps.product-tags.outputs.previous }}\n"
)
for job_name, build in (("homebrew-verify", "Build Homebrew archive contract"), ("goreleaser", "Run GoReleaser")):
    body = job(release, job_name)
    names = re.findall(r"^      - name: (.+)$", body, re.M)
    require(names.count(naming) == 1 and names.count(build) == 1,
            job_name + ": one step that names the product tags and one build")
    require(names.index(naming) < names.index(build), job_name + ": the tags are named before the build")
    # Without the whole history the checkout holds no earlier tag, and the naming step stops a
    # release whose tag is already pushed.
    require(re.search(r"^      - uses: actions/checkout@[^\n]*\n        with:\n          fetch-depth: 0\n", body, re.M),
            job_name + ": the checkout does not fetch the whole history")
    named = step(body, naming)
    require(named.startswith(naming_body), job_name + ": the naming step is not the contract's")
    require(all(not line.strip() or line.lstrip().startswith("#") for line in named[len(naming_body):].splitlines()),
            job_name + ": the naming step has lines the contract does not know")
    require(step(body, build).startswith(handed), job_name + ": " + build + " is not handed both tags")
    require("goreleaser " in step(body, build), job_name + ": " + build + " no longer runs GoReleaser")

# Exactly those two steps, and never the job's whole environment: a later step of the
# release job runs GoReleaser in a repository of its own, where these tags do not exist.
require(release.count("GORELEASER_CURRENT_TAG") == 2 and release.count("GORELEASER_PREVIOUS_TAG") == 2,
        "the tags reach a step other than the two builds")
require(release.count("steps.product-tags.outputs.") == 4, "the tags are read somewhere else")
require(not re.search(r"GORELEASER_[A-Z_]*TAG.*GITHUB_ENV|goreleaser-product-tags.*GITHUB_ENV", release),
        "the tags must not be written to the job's environment")

# release-tag.sh accepts another tag on the release commit only where this script is in it.
require('"$SHA:scripts/goreleaser-product-tags.sh"' in (root / "scripts/release-tag.sh").read_text(),
        "release-tag.sh does not look for scripts/goreleaser-product-tags.sh at the release commit")

for gate in (root / "Makefile", root / ".github/workflows/ci.yml"):
    require("bash scripts/test-goreleaser-product-tags.sh" in gate.read_text(),
            gate.name + " does not run this test")
PY

# GoReleaser itself. Without the two names it takes the app tag; with them it builds the product's.
if ! command -v goreleaser >/dev/null 2>&1 || ! command -v go >/dev/null 2>&1; then
  printf 'NOT RUN test-goreleaser-product-tags: goreleaser or go missing; the rows that build with GoReleaser did not run\n' >&2
  [ "${WITSELF_TEST_REQUIRE_GORELEASER:-}" != 1 ] || fail 'WITSELF_TEST_REQUIRE_GORELEASER=1 and GoReleaser cannot run'
  printf 'GoReleaser product tag tests passed (script and workflow rows only)\n'
  exit 0
fi

# build CASE COMMIT EVENT REF_TYPE REF_NAME with|without GORELEASER-ARGUMENTS...
built=0 built_tag='' built_previous='' built_version=''
build() {
  local case_name=$1 commit_at=$2 event=$3 ref_type=$4 ref_name=$5 names=$6 current='' previous=''
  shift 6
  tags_at "$commit_at" "$event" "$ref_type" "$ref_name"
  [ "$rc" -eq 0 ] || fail "$case_name: the script failed: $(cat "$work/stderr")"
  if [ "$names" = with ]; then
    current=${out%%$'\n'*}; current=${current#current=}
    previous=${out##*$'\n'}; previous=${previous#previous=}
  fi
  built=0
  ( cd "$repo" && env -u GITHUB_TOKEN -u GORELEASER_CURRENT_TAG -u GORELEASER_PREVIOUS_TAG \
      ${current:+GORELEASER_CURRENT_TAG="$current"} ${previous:+GORELEASER_PREVIOUS_TAG="$previous"} \
      GOTOOLCHAIN=local GOWORK=off goreleaser "$@" > "$work/goreleaser.log" 2>&1 ) || built=$?
  built_tag='' built_previous='' built_version=''
  if [ "$built" -eq 0 ]; then
    built_tag=$(jq -er '.tag' "$repo/dist/metadata.json") || fail "$case_name: no tag in metadata.json"
    built_previous=$(jq -r '.previous_tag' "$repo/dist/metadata.json")
    built_version=$(jq -er '.version' "$repo/dist/metadata.json") || fail "$case_name: no version in metadata.json"
  fi
}
expect_built() {
  [ "$built" -eq 0 ] || { tail -n 20 "$work/goreleaser.log" >&2; fail "$1: GoReleaser exit $built"; }
  [ "$built_tag" = "$2" ] || fail "$1: GoReleaser built tag [$built_tag], expected $2"
  [ "$built_previous" = "$3" ] || fail "$1: GoReleaser took [$built_previous] as the previous tag, expected $3"
  [[ "$built_version" =~ $4 ]] || fail "$1: GoReleaser built version [$built_version]"
}

CASE='GoReleaser, a manual snapshot above an app tag'
build "$CASE" "$c6" workflow_dispatch branch main with release --snapshot --clean
expect_built "$CASE" v1.0.1 v1.0.0 '^1\.0\.1-SNAPSHOT-[0-9a-f]+$'

CASE='GoReleaser, a release whose commit also carries an app tag'
build "$CASE" "$c4" push tag v1.0.1 with release --clean --skip=publish,announce
expect_built "$CASE" v1.0.1 v1.0.0 '^1\.0\.1$'

CASE='GoReleaser, a release with an app tag since the release before'
build "$CASE" "$c7" push tag v1.0.2 with release --clean --skip=publish,announce
expect_built "$CASE" v1.0.2 v1.0.1 '^1\.0\.2$'

# The same three builds without the names: if GoReleaser came to choose the product's tags by
# itself these rows fail, and the names and this test can go. A build that stops must stop over
# an app tag: one that stops for any other reason says nothing about the tags.
stopped_on_app_tag() {
  [ "$built" -ne 0 ] || return 1
  if ! grep -Fq 'witself-ios-' "$work/goreleaser.log"; then
    tail -n 20 "$work/goreleaser.log" >&2
    fail "$1: GoReleaser alone stopped for a reason other than an app tag"
  fi
}

CASE='GoReleaser alone, a manual snapshot above an app tag'
build "$CASE" "$c6" workflow_dispatch branch main without release --snapshot --clean
stopped_on_app_tag "$CASE" || [ "$built_tag" != v1.0.1 ] || fail "$CASE: GoReleaser took the product tag by itself"

CASE='GoReleaser alone, a release whose commit also carries an app tag'
build "$CASE" "$c4" push tag v1.0.1 without release --clean --skip=publish,announce
stopped_on_app_tag "$CASE" || [ "$built_tag" != v1.0.1 ] || [ "$built_previous" != v1.0.0 ] \
  || fail "$CASE: GoReleaser took the product tags by itself"

CASE='GoReleaser alone, a release with an app tag since the release before'
build "$CASE" "$c7" push tag v1.0.2 without release --clean --skip=publish,announce
stopped_on_app_tag "$CASE" || [ "$built_previous" != v1.0.1 ] || fail "$CASE: GoReleaser took the product's previous tag by itself"

printf 'GoReleaser product tag tests passed\n'
