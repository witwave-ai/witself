#!/usr/bin/env bash
# Exercise host orchestration without Go, Docker, network access or a database.
set -euo pipefail
script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/build-postgres16-linux.sh
work=$(mktemp -d "${TMPDIR:-/tmp}/pg16.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
work=$(cd "$work" && pwd -P)
export work
out=$work/result
export out
mkdir "$work/bin"
export PATH=$work/bin:$PATH
archive=postgresql-16.16-linux-amd64.zip
fake_digest=$(printf 'good' | shasum -a 256)
fake_digest=${fake_digest%% *}
export fake_digest
cat > "$work/bin/uname" <<'SH'
#!/bin/bash
case "$scenario:$1" in
  os:-s) echo Darwin ;;
  arch:-m) echo arm64 ;;
  *:-s) echo Linux ;;
  *:-m) echo x86_64 ;;
esac
SH
cat > "$work/bin/id" <<'SH'
#!/bin/bash
echo 1001
SH
cat > "$work/bin/curl" <<'SH'
#!/bin/bash
echo download >> "$work/events"
while [[ $1 != --output ]]; do shift; done
case "$scenario" in
  "bad-${2##*/}") printf 'evil' > "$2" ;;
  *) printf 'good' > "$2" ;;
esac
SH
cat > "$work/bin/go" <<'SH'
#!/bin/bash
set -eu
[[ $CGO_ENABLED == 0 && $GOOS == linux && $GOARCH == amd64 ]]
while [[ $1 != -o ]]; do shift; done
case ${2##*/} in
  postgresql-stage) cp "$work/reader" "$2" ;;
  pgstage.test) cp "$work/proof" "$2"; echo "$scenario" > "$out/tools/scenario" ;;
  component-release) : > "$2" ;;
  *) exit 1 ;;
esac
chmod 755 "$2"
SH
cat > "$work/reader" <<'SH'
#!/bin/bash
set -eu
case $1 in
  plan)
    printf '1\tpg.tar.bz2\tpostgresql-16.16-linux-amd64.zip\tubuntu@sha256:%s\n' "$fake_digest"
    size=4
    if [[ $scenario == size ]]; then size=5; fi
    for name in pg.tar.bz2 snowball boost icu gcc.deb; do
      printf '%s\thttps://example.invalid/%s\t%s\t%s\n' "$name" "$name" "$size" "$fake_digest"
    done ;;
  packages) printf 'gcc\tamd64\t2\n' ;;
  verify) [[ $(cat "$3") == good ]]; printf 'postgresql-16.16-linux-amd64.zip 4 %s\n' "$fake_digest" ;;
  *) exit 1 ;;
esac
SH
cat > "$work/proof" <<'SH'
#!/bin/bash
set -eu
[[ $WITSELF_TEST_REQUIRE_PG16_NATIVE == 1 && $WITSELF_TEST_REQUIRE_PG16_FLOOR == 1 ]]
[[ $WITSELF_TEST_PG16_NATIVE_ARTIFACTS == "${0%/tools/*}/artifacts" ]]
[[ $1 == -test.v && $2 == -test.count=1 && $3 == -test.run && $4 == ^Test*'$' ]]
name=${4#^}
name=${name%$}
scenario=$(cat "${0%/*}/scenario")
if [[ $name == TestPostgres16Relocation ]]; then
  echo 'NOT RUN TestPostgres16Relocation: system libpq absent in declared floor builder' >&2
  if [[ $scenario == second ]]; then echo 'NOT RUN extra' >&2; fi
fi
case "$scenario" in
  nopass) exit 0 ;;
  skip) echo "--- SKIP: $name (0.01s)" ;;
  twice) echo "--- PASS: $name (0.01s)" ;;
  renamed) name=Wrong ;;
  stderr) echo unexpected >&2 ;;
  testfail) exit 2 ;;
esac
echo "--- PASS: $name (0.01s)"
SH
cat > "$work/bin/docker" <<'SH'
#!/bin/bash
set -eu
echo "$1" >> "$work/events"
case $1 in
  pull) [[ $2 == "ubuntu@sha256:$fake_digest" ]] ;;
  image)
    if [[ $scenario == image ]]; then echo wrong; else echo "ubuntu@sha256:$fake_digest"; fi ;;
  run)
    [[ " $* " == *" --rm "* && " $* " == *" --network none "* && " $* " == *" --user 1001:1001 "* ]]
    [[ " $* " == *" $out:$out "* && " $* " == *" $out/tools:$out/tools:ro "* && " $* " == *" $out/downloads:$out/downloads:ro "* ]]
    [[ " $* " == *" ubuntu@sha256:$fake_digest /bin/sleep 7200 " ]]
    touch "$work/live" ;;
  rm) [[ $2 == -f ]]; rm -f "$work/live" ;;
  exec)
    [[ -f $work/live && $2 == --user ]]
    if [[ $3 == 0:0 ]]; then
      [[ " $* " == *'PATH=/usr/sbin:/usr/bin:/sbin:/bin'* && " $* " == *'dpkg -i'* ]]
      exit 0
    fi
    [[ $3 == 1001:1001 ]]
    shift 7
    steps=$1
    shift
    [[ $2 == "$out" ]]
    echo "$1 ${3-}" >> "$work/events"
    case $1 in
      check)
        if [[ $3 == before ]]; then
          printf 'base\tamd64\t1\n' > "$out/logs/before"
          if [[ $scenario != missing ]]; then printf 'gcc\tamd64\t1\n' >> "$out/logs/before"; fi
        else
          version=2
          if [[ $scenario == version ]]; then version=3; fi
          printf 'base\tamd64\t1\ngcc\tamd64\t%s\n' "$version" > "$out/logs/after"
          case "$scenario" in
            extra) printf 'extra\tamd64\t1\n' >> "$out/logs/after" ;;
            missing) printf 'base\tamd64\t1\n' > "$out/logs/after" ;;
            architecture) printf 'base\tamd64\t1\ngcc\tarm64\t2\n' > "$out/logs/after" ;;
          esac
          /bin/bash "$steps" package-delta "$out"
        fi ;;
      make)
        echo 'private build output'
        case $scenario in
          fail) exit 1 ;;
          term) kill -TERM "$PPID"; exec sleep 15 ;;
        esac ;;
      pack)
        mkdir "$out/artifacts"
        printf good > "$out/artifacts/postgresql-16.16-linux-amd64.zip" ;;
      test) /bin/bash "$steps" "$@" ;;
      smoke)
        case $scenario in
          smoke) exit 1 ;;
          copy) printf evil > "$out/artifacts/postgresql-16.16-linux-amd64.zip" ;;
        esac ;;
      unpack|configure|probe|install|prepare) ;;
      *) exit 1 ;;
    esac ;;
  *) exit 1 ;;
esac
SH
chmod +x "$work"/bin/*
fail() { printf 'build test failed (%s) %s\n' "$scenario" "$1" >&2; exit 1; }

reject() {
  scenario=$1
  export scenario
  shift
  : > "$work/events"
  if bash "$script" "$@" > "$work/stdout" 2> "$work/stderr"; then fail 'unexpected success'; fi
  [[ ! -s $work/stdout && -s $work/stderr && ! -s $work/events ]] || fail 'argument side effect'
  [[ ! -e $out ]] || fail 'created output'
}
reject none
reject flag --out
reject empty --out ''
reject wrong --output "$out"
reject extra --out "$out" x
reject relative --out relative
reject unsafe --out "$out space"
reject parent --out "$out/missing"
reject traversal --out "$work/../result"
reject existing --out "$work/bin"
reject os --out "$out"
reject arch --out "$out"
grep -Fq 'requires Linux amd64' "$work/stderr" || fail platform

for scenario in bad-pg.tar.bz2 bad-snowball bad-boost bad-icu bad-gcc.deb size image \
  version architecture extra missing fail term nopass skip twice renamed stderr testfail second smoke copy success; do
  export scenario
  rm -rf "$out"
  : > "$work/events"
  started=$SECONDS
  status=0
  bash "$script" --out "$out" > "$work/stdout" 2> "$work/stderr" || status=$?
  [[ ! -e $work/live && ! -e $out/.archive.tmp ]] || fail cleanup
  case $scenario in
    bad-*|size) expected=download-; if grep -Eq '^(run|pull)$' "$work/events"; then fail 'docker reached'; fi ;;
    image) expected=image; if grep -qx run "$work/events"; then fail 'container started'; fi ;;
    version|architecture|extra|missing) expected=check-after ;;
    fail|term) expected='make' ;;
    second) expected=TestPostgres16Relocation ;;
    smoke) expected=smoke ;;
    copy) expected=publish ;;
    success)
      [[ $status == 0 && ! -s $work/stderr && $(cat "$out/$archive") == good ]] || fail publication
      printf '%s 4 %s\n' "$archive" "$fake_digest" > "$work/receipt"
      cmp -s "$work/receipt" "$work/stdout" || fail receipt
      for name in NativeInventory Relocation RuntimeFloor; do
        [[ $(grep -cx "test TestPostgres16$name" "$work/events") == 1 ]] || fail 'proof count'
      done
      continue ;;
    *) expected=TestPostgres16NativeInventory ;;
  esac
  [[ $status != 0 && ! -s $work/stdout && ! -e $out/$archive ]] || fail 'published on failure'
  grep -Fq "failed at $expected" "$work/stderr" || { cat "$work/stderr"; fail 'wrong refusal'; }
  grep -Fq "$out/logs/" "$work/stderr" || fail 'missing log path'
  [[ $(wc -l < "$work/stderr") == 1 ]] || fail 'leaked output'
  if [[ $scenario == term ]]; then
    [[ $status == 143 && $((SECONDS-started)) -lt 10 && -s $out/logs/make.log ]] || fail signal
  fi
done
printf 'PostgreSQL build orchestration tests passed\n'
