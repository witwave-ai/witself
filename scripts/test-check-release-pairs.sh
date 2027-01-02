#!/usr/bin/env bash
# scripts/check-release-pairs.sh against a small repository and a stand-in for go that writes a
# stand-in for the verb. Nothing here reaches the network or this checkout's worktrees.
set -euo pipefail

umask 077
SOURCE_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
TEST_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/witself-pairs-test.XXXXXX")
TEST_ROOT=$(cd "$TEST_ROOT" && pwd -P)
trap 'rm -rf "$TEST_ROOT"' EXIT
trap 'exit 1' INT TERM
fail() { printf 'check release pairs test: FAIL %s\n' "$*" >&2; exit 1; }
REPO=$TEST_ROOT/repo
SCRIPT=$REPO/scripts/check-release-pairs.sh
export OUT=$TEST_ROOT/out
mkdir -p "$REPO/scripts/lib" "$REPO/tools/component-release" "$OUT" "$TEST_ROOT/bin" "$TEST_ROOT/tmp"
export TMPDIR=$TEST_ROOT/tmp
export GIT_AUTHOR_NAME='Release Fixture' GIT_AUTHOR_EMAIL='release@example.invalid'
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null

cp "$SOURCE_ROOT/scripts/check-release-pairs.sh" "$REPO/scripts/"
cp "$SOURCE_ROOT/scripts/lib/release-ops.sh" "$REPO/scripts/lib/"
printf 'release\n' > "$REPO/tools/component-release/main.go"
git -C "$REPO" init -q
git -C "$REPO" add .
git -C "$REPO" commit -qm release
SHA=$(git -C "$REPO" rev-parse HEAD)
# The manager's checkout stands at a later commit.
printf 'later\n' > "$REPO/tools/component-release/main.go"
git -C "$REPO" commit -qam later
[ "$(git -C "$REPO" rev-parse HEAD)" != "$SHA" ] || fail 'the checkout must stand at another commit'

cat > "$TEST_ROOT/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
pwd -P > "$OUT/go-folder"
git rev-parse HEAD > "$OUT/go-head"
git status --porcelain > "$OUT/go-status"
printf '<%s>' "$@" > "$OUT/go-arguments"
case "$SCENARIO" in
  build-fails) exit 1 ;;
  interrupted) kill -TERM "$(cat "$OUT/pid")" ;;
esac
while [ "$1" != -o ]; do shift; done
cp "$VERB" "$2"
chmod 700 "$2"
GO
cat > "$TEST_ROOT/verb" <<'VERB'
#!/usr/bin/env bash
set -euo pipefail
printf '<%s>' "$@" > "$OUT/verb-arguments"
[ ! -e "$7" ] || printf 'there\n' > "$OUT/evidence-exists"
pair="$1 v1.2.3 $(printf '%040d' 1) $(printf '%064d' 2)"
pair=${pair/#pairs/pair}
case "$SCENARIO" in
  none) printf 'pairs none\n' ;;
  pair) printf '%s none\n' "$pair" ;;
  two-pairs) printf '%s none\n%s %064d\n' "$pair" "$pair" 3 ;;
  refuses) printf 'component-release: pairs refused: receipt commit\n' >&2; exit 1 ;;
  refuses-with-line) printf 'pairs none\n'; exit 1 ;;
  no-line) ;;
  sixth-word) printf '%s none more\n' "$pair" ;;
  four-words) printf '%s\n' "$pair" ;;
  short-digest) printf 'pair v1.2.3 %040d %063d none\n' 1 2 ;;
  none-then-pair) printf 'pairs none\n%s none\n' "$pair" ;;
  pair-then-none) printf '%s none\npairs none' "$pair" ;;
esac
VERB
chmod 700 "$TEST_ROOT/bin/go"
export VERB=$TEST_ROOT/verb PATH=$TEST_ROOT/bin:$PATH
git -C "$REPO" worktree list > "$TEST_ROOT/worktrees"

# run SCENARIO ARGUMENT...: the last line, the status, and that nothing stays behind.
run() {
  export SCENARIO=$1
  shift
  rm -rf "$OUT"
  mkdir "$OUT"
  "$BASH" "$SCRIPT" "$@" > "$OUT/stdout" 2> "$OUT/stderr" &
  printf '%s\n' "$!" > "$OUT/pid"
  RC=0
  wait "$!" || RC=$?
  git -C "$REPO" worktree list | cmp -s - "$TEST_ROOT/worktrees" || fail "$SCENARIO left a worktree"
  [ -z "$(ls -A "$TMPDIR")" ] || fail "$SCENARIO left a private folder"
}
# expect STATUS LINE
expect() {
  [ "$RC" = "$1" ] || fail "$SCENARIO exit $RC, expected $1"
  [ "$(tail -n 1 "$OUT/stdout")" = "check-release-pairs: $2" ] || fail "$SCENARIO final line mismatch"
}

run none 1.2.4 --commit "$SHA"
expect 0 'PASS no pair'
# The program is built from the release commit in a folder of its own, not from the checkout.
[ "$(cat "$OUT/go-head")" = "$SHA" ] || fail 'the program was not built at the release commit'
case "$(cat "$OUT/go-folder")" in "$TMPDIR"/*/worktree) ;; *) fail 'the program was not built in the private worktree' ;; esac
[ ! -s "$OUT/go-status" ] || fail 'the private worktree was not clean'
case "$(cat "$OUT/go-arguments")" in '<build><-buildvcs=true><-o><'*'><./tools/component-release>') ;; *) fail 'build arguments' ;; esac
case "$(cat "$OUT/verb-arguments")" in "<pairs><--tag><v1.2.4><--commit><$SHA><--evidence><$TMPDIR/"*'>') ;; *) fail 'verb arguments' ;; esac
[ ! -e "$OUT/evidence-exists" ] || fail 'the folder that stands for no evidence exists'

mkdir "$TEST_ROOT/evidence"
cd "$TEST_ROOT"
run pair 1.2.4 --commit "$SHA" --evidence evidence
expect 0 "PASS 1 pairs at ${SHA:0:8}"
[ "$(cat "$OUT/verb-arguments")" = "<pairs><--tag><v1.2.4><--commit><$SHA><--evidence><$TEST_ROOT/evidence>" ] || fail 'the evidence folder is not absolute'
run pair 1.2.4 --commit "$SHA" --evidence "$TEST_ROOT/evidence"
expect 0 "PASS 1 pairs at ${SHA:0:8}"
[ -e "$OUT/evidence-exists" ] || fail 'an absolute evidence folder was changed'
run two-pairs 1.2.4 --commit "$SHA"
expect 0 "PASS 2 pairs at ${SHA:0:8}"

run refuses 1.2.4 --commit "$SHA"
expect 1 'FAIL the program of the release commit refuses its update pairs'
grep -Fxq 'component-release: pairs refused: receipt commit' "$OUT/stderr" || fail 'the refusal of the program is not shown'
run refuses-with-line 1.2.4 --commit "$SHA"
expect 1 'FAIL the program of the release commit refuses its update pairs'
run build-fails 1.2.4 --commit "$SHA"
expect 1 'FAIL cannot build the program of the release commit'
[ ! -e "$OUT/verb-arguments" ] || fail 'a program ran although the build failed'
run unknown-commit 1.2.4 --commit "$(printf '%040d' 1)"
expect 1 'FAIL cannot check out the release commit'
[ ! -e "$OUT/go-head" ] || fail 'a program was built although the commit is unknown'
run interrupted 1.2.4 --commit "$SHA"
expect 1 'FAIL interrupted'
for scenario in no-line sixth-word four-words short-digest none-then-pair pair-then-none; do
  run "$scenario" 1.2.4 --commit "$SHA"
  expect 1 'FAIL the program of the release commit gave an unknown answer'
done

run none --help
[ "$RC" = 0 ] || fail 'help exit'
grep -q '^usage: scripts/check-release-pairs.sh ' "$OUT/stdout" || fail 'help text'
for arguments in '' '1.2.4' "v1.2.4 --commit $SHA" '1.2.4 --commit main' "1.2.4 --commit $SHA --evidence" "1.2.4 --commit $SHA --other" "1.2.4 1.2.5 --commit $SHA"; do
  # shellcheck disable=SC2086
  run none $arguments
  [ "$RC" = 2 ] && [ ! -e "$OUT/go-head" ] || fail "accepted the arguments: $arguments"
done
printf 'check release pairs test: PASS\n'
