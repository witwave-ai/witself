#!/bin/bash
# Each invocation owns just one step. The caller supplies an absolute build root.
set -euo pipefail
if [[ ${1-} != --clean ]]; then
  exec -c /bin/bash --noprofile --norc "$0" --clean "$@"
fi
shift
umask 0022
export PATH=/usr/bin:/bin LC_ALL=C TZ=UTC
export -n PWD SHLVL
step=$1
out=$2
shift 2
tools=$out/tools
stage=$tools/postgresql-stage
source_dir=$out/source
pins=$tools/build-postgres16-linux.json
IFS=$'\t' read -r SOURCE_DATE_EPOCH source_name archive _ < "$tools/plan"
export SOURCE_DATE_EPOCH
private=$(mktemp -d "$out/.step.XXXXXXXX")
trap 'rm -rf "$private"' EXIT
mkdir -m 700 "$private/home" "$private/tmp"
export HOME=$private/home TMPDIR=$private/tmp

absent_prefix() {
  [[ ! -e /witself-logical-prefix && ! -L /witself-logical-prefix ]] || return 1
}

# Compare complete package vectors, including architecture. A removed
# package, a duplicate or a change outside the pinned delta is an error.
package_delta() {
  "$stage" packages "$pins" | sort > "$private/expected"
  awk -F '\t' '
    NF != 3 {exit 1}
    FILENAME == ARGV[1] {
      if ($1 in old) exit 1
      old[$1]=$0
      next
    }
    {
      if ($1 in seen) exit 1
      seen[$1]=1
      if ($0 != old[$1]) print
      delete old[$1]
    }
    END { for (name in old) exit 1 }
  ' "$out/logs/before" "$out/logs/after" | sort > "$private/actual"
  cmp "$private/expected" "$private/actual"
}

check() {
  [[ $1 == before || $1 == after ]] || return 1
  [[ $(getconf GNU_LIBC_VERSION) == 'glibc 2.35' ]] || return 1
  if command -v bison || command -v flex; then return 1; fi
  /sbin/ldconfig -p > "$private/libs"
  if grep -F 'libpq.so' "$private/libs"; then return 1; fi
  dpkg-query -W -f='${db:Status-Status}\t${Package}\t${Architecture}\t${Version}\n' |
    awk -F '\t' '$1 == "installed" {print $2 "\t" $3 "\t" $4}' > "$out/logs/$1"
  [[ -s $out/logs/$1 ]] || return 1
  if [[ $1 == after ]]; then package_delta; fi
}

prove() {
  local test=$1 builder=$2 stdout=$out/logs/$1.stdout stderr=$out/logs/$1.stderr
  case "$test" in
    TestPostgres16NativeInventory|TestPostgres16Relocation|TestPostgres16RuntimeFloor) ;;
    *) return 1 ;;
  esac
  WITSELF_TEST_PG16_NATIVE_ARTIFACTS="$out/artifacts" \
    WITSELF_TEST_REQUIRE_PG16_NATIVE=1 WITSELF_TEST_REQUIRE_PG16_FLOOR=1 \
    "$tools/pgstage.test" -test.v -test.count=1 -test.run "^$test$" > "$stdout" 2> "$stderr"
  awk -v name="$test" '
    /SKIP|NOT RUN|--- FAIL:/ {bad=1}
    /--- PASS:/ {passes++; if ($1 != "---" || $2 != "PASS:" || $3 != name) bad=1}
    END {exit (bad || passes != 1)}
  ' "$stdout"
  : > "$private/stderr"
  if [[ $test == TestPostgres16Relocation && $builder == floor ]]; then
    printf '%s\n' 'NOT RUN TestPostgres16Relocation: system libpq absent in declared floor builder' > "$private/stderr"
  fi
  cmp "$private/stderr" "$stderr"
}

absent_prefix
case "$step" in
  check) check "$1" ;;
  package-delta) package_delta ;;
  unpack)
    mkdir "$source_dir"
    tar -xjf "$out/downloads/$source_name" -C "$source_dir" --strip-components=1
    ;;
  configure)
    cd "$source_dir"
    # Keep the literal linker and make escapes.
    # shellcheck disable=SC2016
    CC=/usr/bin/gcc CFLAGS='-O2 -march=x86-64 -mtune=generic' \
      LDFLAGS='-Wl,-z,relro,-z,now,--enable-new-dtags,-rpath,\$$ORIGIN/../lib' \
      ./configure --prefix=/witself-logical-prefix/postgresql --without-icu --without-readline --without-zlib --disable-rpath \
      2>&1 | tee "$private/configure"
    if grep -Ei 'unrecognized option' "$private/configure"; then exit 1; fi
    ;;
  make) cd "$source_dir"; make -j1 ;;
  probe) "$stage" probe "$source_dir" "$out" ;;
  install)
    mkdir -m 700 "$out/stage"
    cd "$source_dir"
    make -j1 install DESTDIR="$out/stage"
    ;;
  prepare) "$stage" prepare "$out" "$1" "$pins" "$tools/ci-postgres16-windows.json" ;;
  pack)
    "$tools/component-release" postgresql --stage "$out/packer-stage" --out "$out/artifacts/$archive"
    "$stage" index "$out"
    ;;
  test) prove "$1" "$2" ;;
  smoke) "$stage" smoke "$out" ;;
  *) exit 1 ;;
esac
absent_prefix
