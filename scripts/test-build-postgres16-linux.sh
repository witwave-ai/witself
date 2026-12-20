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
case "$scenario:$1" in
  root:-u) echo 0 ;;
  *:-u) echo 1001 ;;
  *:-g) echo 1002 ;;
  *) exit 1 ;;
esac
SH
cat > "$work/bin/mv" <<'SH'
#!/bin/bash
/bin/mv "$@" || exit 1
if [[ $scenario == publish-term ]]; then kill -TERM "$PPID"; fi
SH
cat > "$work/bin/curl" <<'SH'
#!/bin/bash
set -eu
echo "curl $*" >> "$work/events"
while [[ $1 != --output ]]; do shift; done
case "$scenario" in
  "bad-${2##*/}") printf 'evil' > "$2" ;;
  *) printf 'good' > "$2" ;;
esac
SH
cat > "$work/bin/go" <<'SH'
#!/bin/bash
set -eu
[[ $CGO_ENABLED == 0 && $GOOS == linux && $GOARCH == amd64 ]] || exit 1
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
  verify) [[ $(cat "$3") == good ]] || exit 1; printf 'postgresql-16.16-linux-amd64.zip 4 %s\n' "$fake_digest" ;;
  *) exit 1 ;;
esac
SH
cat > "$work/proof" <<'SH'
#!/bin/bash
set -eu
[[ $WITSELF_TEST_REQUIRE_PG16_NATIVE == 1 && $WITSELF_TEST_REQUIRE_PG16_FLOOR == 1 ]] || exit 1
[[ $WITSELF_TEST_PG16_NATIVE_ARTIFACTS == "${0%/tools/*}/artifacts" ]] || exit 1
[[ $1 == -test.v && $2 == -test.count=1 && $3 == -test.run && $4 == ^Test*'$' ]] || exit 1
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
case $1 in
  pull|image|run) echo "$1" >> "$work/events" ;;
esac
case $1 in
  pull) [[ $2 == "ubuntu@sha256:$fake_digest" ]] || exit 1 ;;
  image)
    if [[ $scenario == image ]]; then echo wrong; else echo "ubuntu@sha256:$fake_digest"; fi ;;
  run)
    [[ $2 == --detach && $3 == --rm && $4 == --name && $5 == postgres16-?* ]] || exit 1
    echo "$5" > "$work/name"
    [[ " $* " == *" --rm "* && " $* " == *" --network none "* && " $* " == *" --user 1001:1002 "* ]] || exit 1
    [[ " $* " == *" $out:$out "* && " $* " == *" $out/tools:$out/tools:ro "* && " $* " == *" $out/downloads:$out/downloads:ro "* ]] || exit 1
    [[ " $* " == *" ubuntu@sha256:$fake_digest /bin/sleep 7200 " ]] || exit 1
    if [[ $scenario == late ]]; then
      # Simulate a run that creates its container after the first rm.
      trap '' TERM
      kill -TERM "$PPID"
      until [[ -f $work/attempt ]]; do
        (( SECONDS < 30 )) || exit 1
        sleep 0.05
      done
      echo created >> "$work/events"
    fi
    touch "$work/live" ;;
  rm)
    [[ $# == 3 && $2 == -f && $3 == "$(cat "$work/name")" ]] || exit 1
    echo rm >> "$work/events"
    if [[ $scenario == late && ! -f $work/attempt ]]; then
      touch "$work/attempt"
      exit 1
    fi
    rm "$work/live" ;;
  exec)
    [[ -f $work/live && $2 == --user && $4 == "$(cat "$work/name")" ]] || exit 1
    [[ $5 == /bin/bash && $6 == --noprofile && $7 == --norc ]] || exit 1
    if [[ $3 == 0:0 ]]; then
      [[ $# == 14 && $8 == -c && $9 == *'exec -c /bin/bash '* && ${10} == root ]] || exit 1
      [[ ${12} == "$out/downloads" && ${13} == 1001 && ${14} == 1002 ]] || exit 1
      [[ " $* " == *'PATH=/usr/sbin:/usr/bin:/sbin:/bin'* && " $* " == *'dpkg -i'* ]] || exit 1
      echo root >> "$work/events"
      exit 0
    fi
    [[ $3 == 1001:1002 ]] || exit 1
    shift 7
    steps=$1
    shift
    [[ $2 == "$out" ]] || exit 1
    echo "$1${3+ ${*:3}}" >> "$work/events"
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
            removed) printf 'gcc\tamd64\t2\n' > "$out/logs/after" ;;
            missing) printf 'base\tamd64\t1\n' > "$out/logs/after" ;;
            architecture) printf 'base\tamd64\t1\ngcc\tarm64\t2\n' > "$out/logs/after" ;;
          esac
          /bin/bash "$steps" package-delta "$out"
        fi ;;
      make)
        echo 'private build output'
        case $scenario in
          fail) exit 1 ;;
          term) kill -TERM "$PPID"; exec sleep 120 ;;
        esac ;;
      pack)
        mkdir "$out/artifacts"
        printf good > "$out/artifacts/postgresql-16.16-linux-amd64.zip" ;;
      test) /bin/bash "$steps" "$@" ;;
      smoke)
        [[ ! -e $out/postgresql-16.16-linux-amd64.zip ]] || exit 1
        case $scenario in
          smoke) mkdir "$out/data"; exit 1 ;;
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
reject root --out "$out"
grep -Fq 'unprivileged' "$work/stderr" || fail root
ln -s "$work" "$work/linked"
reject linked --out "$work/linked/result"
grep -Fq 'linked output parent' "$work/stderr" || fail parent

{
  for name in pg.tar.bz2 snowball boost icu gcc.deb; do
    echo "curl --fail --silent --show-error --proto =https --tlsv1.2 --connect-timeout 20 --max-time 180 --retry 2 --output $out/downloads/$name https://example.invalid/$name"
  done
  cat <<'EVENTS'
pull
image
run
check before
root
check after
unpack floor
configure floor
make floor
probe floor
install floor
prepare floor
pack floor
test TestPostgres16NativeInventory floor
test TestPostgres16Relocation floor
test TestPostgres16RuntimeFloor floor
smoke
rm
EVENTS
} > "$work/expected"

for scenario in bad-pg.tar.bz2 bad-snowball bad-boost bad-icu bad-gcc.deb size image late \
  version architecture extra missing removed fail term nopass skip twice renamed stderr testfail second smoke copy publish-term success; do
  export scenario
  rm -rf "$out"
  : > "$work/events"
  started=$SECONDS
  status=0
  bash "$script" --out "$out" > "$work/stdout" 2> "$work/stderr" || status=$?
  [[ ! -e $work/live && ! -e $out/.archive.tmp && ! -e $out/data ]] || fail cleanup
  case $scenario in
    bad-*|size)
      expected=download-${scenario#bad-}
      reason='digest differs'
      if [[ $scenario == size ]]; then expected=download-pg.tar.bz2; reason='size differs'; fi
      grep -Fxq "PostgreSQL build: $reason" "$out/logs/$expected.log" || fail 'download reason'
      if grep -Eq '^(run|pull)$' "$work/events"; then fail 'docker reached'; fi ;;
    image) expected=image; if grep -qx run "$work/events"; then fail 'container started'; fi ;;
    late)
      expected=container
      [[ $status == 143 && $(tail -n 3 "$work/events") == $'rm\ncreated\nrm' ]] || fail 'late container' ;;
    version|architecture|extra|missing|removed) expected=check-after ;;
    fail|term) expected='make' ;;
    second) expected=TestPostgres16Relocation ;;
    smoke) expected=smoke ;;
    copy|publish-term) expected=publish ;;
    success)
      [[ $status == 0 && ! -s $work/stderr && $(cat "$out/$archive") == good ]] || fail publication
      printf '%s 4 %s\n' "$archive" "$fake_digest" > "$work/receipt"
      cmp -s "$work/receipt" "$work/stdout" || fail receipt
      cmp -s "$work/expected" "$work/events" || fail 'wrong build sequence'
      continue ;;
    *) expected=TestPostgres16NativeInventory ;;
  esac
  [[ $status != 0 && ! -s $work/stdout && ! -e $out/$archive ]] || fail 'published on failure'
  grep -Fq "failed at $expected" "$work/stderr" || { cat "$work/stderr"; fail 'wrong refusal'; }
  grep -Fq "$out/logs/" "$work/stderr" || fail 'missing log path'
  [[ $(wc -l < "$work/stderr") -eq 1 ]] || fail 'leaked output'
  if [[ $scenario == publish-term ]]; then
    [[ $status == 143 ]] || fail 'signal after move'
  fi
  if [[ $scenario == term ]]; then
    [[ $(grep -cx rm "$work/events") -eq 2 ]] || fail 'second removal'
    [[ $status == 143 && $((SECONDS-started)) -lt 100 && -s $out/logs/make.log ]] || fail signal
  fi
done
scenario=configure
steps=${script%.sh}-steps.sh
mkdir -p "$work/config/tools" "$work/config/source"
printf '1\tpg.tar.bz2\tarchive\timage\n' > "$work/config/tools/plan"
for message in 'configure: WARNING: unrecognized options: --without-icu' 'configure: checking compiler'; do
  printf '#!/bin/bash\necho "%s"\nexit 0\n' "$message" > "$work/config/source/configure"
  chmod 755 "$work/config/source/configure"
  status=0
  /bin/bash "$steps" configure "$work/config" > "$work/config.log" 2>&1 || status=$?
  grep -Fxq "$message" "$work/config.log" || fail 'configure did not run'
  if [[ $message == *WARNING* ]]; then
    [[ $status != 0 ]] || fail 'accepted unrecognized option'
  else
    [[ $status == 0 ]] || fail 'rejected harmless configure output'
  fi
done
printf 'PostgreSQL build orchestration tests passed\n'
