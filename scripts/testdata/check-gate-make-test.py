"""Run the real check recipe against stand-ins: the overlap through check-gate.py and the serial shapes.

The scratch Makefile is the repository Makefile with the recipes of the steps that cannot run here,
and the scripts check-static names, replaced by a recording stand-in. check, check-static,
check-go-phase, the selection and every variable stay byte for byte. The oracle is the parent's
Makefile rebuilt from the candidate: the selection block, the private target and its phony entry
removed, and check's three selection lines replaced by the three lines they replaced. It keeps
check-static's fifth line, the call of these tests, so each serial shape is compared with the
parent's recipe plus that one line.
"""
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
GO = ['stream', 'race']
PROOFS = ['proof-import', 'proof-read', 'proof-state']
TAIL = ['lint-root', 'lint-windows', 'govulncheck']
STANDINS = {'check-docs': 'docs', 'check-cell-secrets': 'cell-secrets',
            'check-postgres-backup-image': 'backup-image', 'check-go-mod-tidy': 'tidy',
            'check-localcell-stream': 'stream', 'govulncheck': 'govulncheck', 'check-infra': 'infra'}
TODAY = ['\t$(MAKE) check-localcell-stream',
         "\texec bash -c 'coverage_dir=; "
         'cleanup() { if [[ -z $$coverage_dir ]]; then return 0; fi; '
         'if [[ -x $$coverage_dir/storealloc ]] && ! (trap "" INT TERM HUP; exec "$$coverage_dir/storealloc" drop -dir "$$coverage_dir"); '
         'then printf "store-allocation: cleanup kept %s\\n" "$$coverage_dir" >&2; return 1; fi; '
         'rm -rf -- "$$coverage_dir"; return 0; }; '
         'ended() { local i=0; while [[ -n $$! ]] && kill -0 "$$!" 2>/dev/null; do '
         'if [[ $$i -ge 50 ]]; then return 1; fi; sleep 0.1; i=$$((i + 1)); done; return 0; }; '
         'release() { if [[ "$(STORE_TEST_WORKERS)" == 1 ]] || ended; then cleanup; return $$?; fi; '
         'printf "store-allocation: cleanup kept %s\\n" "$$coverage_dir" >&2; return 1; }; '
         'reraise() { trap - "$$1"; kill -s "$$1" "$$$$"; exit 1; }; '
         'finish() { status=$$?; trap - EXIT; '
         'interruption=; trap "interruption=INT" INT; trap "interruption=TERM" TERM; trap "interruption=HUP" HUP; '
         'release || { if [[ $$status -eq 0 ]]; then status=1; fi; }; '
         'if [[ -n $$interruption ]]; then reraise "$$interruption"; fi; exit "$$status"; }; '
         'interrupted() { trap - EXIT; trap "" INT TERM HUP; release; reraise "$$1"; }; '
         'trap finish EXIT; trap "interrupted INT" INT; trap "interrupted TERM" TERM; trap "interrupted HUP" HUP; '
         'coverage_dir=$$(mktemp -d /tmp/witself-check-go.XXXXXX) || exit $$?; '
         '{ trap - INT QUIT; '
         'go build -o "$$coverage_dir/storetest" ./internal/tools/storetest >/dev/null 2>&1 '
         '|| { printf "%s\\n" "store-runner: FAIL build failed" >&2; exit 1; }; '
         'go build -o "$$coverage_dir/storealloc" ./internal/tools/storealloc >/dev/null 2>&1 '
         '|| { printf "%s\\n" "store-allocation: FAIL build failed" >&2; exit 1; }; '
         'converter=$$(go tool -n test2json 2>/dev/null); '
         'if [[ $$? -ne 0 || $$converter != /* || ! -f $$converter || ! -x $$converter ]]; '
         'then printf "%s\\n" "store-runner: FAIL test2json resolution failed" >&2; exit 1; fi; '
         'parts_args=; if [[ "$(LOCALCELL_TEST_PARTS)" != 1 ]]; then part=1; while bash scripts/ci-localcell-tests.sh "$$part" "$(LOCALCELL_TEST_PARTS)" >>"$$coverage_dir/localcell-parts" '
         '|| exit $$?; [[ $$part != "$(LOCALCELL_TEST_PARTS)" ]]; do part=$$((part + 1)); done; parts_args=" -parts \\"$$coverage_dir/localcell-parts\\""; fi; '
         '"$$coverage_dir/storealloc" create -dir "$$coverage_dir" -workers "$(STORE_TEST_WORKERS)" || exit $$?; '
         'allocation_args=; if [[ -f $$coverage_dir/allocation ]]; then allocation_args=" -allocation \\"$$coverage_dir/allocation\\""; fi; '
         'export WITSELF_STORE_TEST_LEDGER="$$coverage_dir/store-ledger.txt"; '
         'exec go test ./... -race -shuffle=on -timeout=$(STORE_TEST_TIMEOUT) -covermode=atomic '
         '-coverprofile="$$coverage_dir/coverage.out" '
         '-exec "\\"$$coverage_dir/storetest\\" -converter \\"$$converter\\" -workers \\"$(STORE_TEST_WORKERS)\\"$$allocation_args$$parts_args"; } <&0 & wait "$$!" || exit $$?; '
         'bash scripts/check-store-ledger.sh "$$coverage_dir/store-ledger.txt"\'',
         '\t$(MAKE) check-infra']
TRACES = ('CHECK_GATE_', 'CHECK_GO_', 'check-go-phase', 'check-gate.py')
CALL = 'call scripts/check-gate.py make check-go-phase check-infra'
INFRA_GREEN, GREEN = 'check-infra: infra gates green', 'check: all gates green'
SERIAL_LINE = 'check-gate: running serially (switch, job limit or unavailable kernel support)'
SAME = "a serial shape differs from the parent's recipe plus check-static's fifth line"
PRIVATE = re.compile(r'postgres://|password|secret|token|bearer', re.I)
SIGNALS = {'hold': False, 'pending': 0}

STANDIN = r'''#!/bin/sh
# A gate step: records its start and end, and can fail, hold, wait or meet its partner.
d=$CHECK_GATE_MAKE_TEST_DIR
case ${0##*/} in
  python3) printf 'call %s\n' "$*" >>"$d/events"; exec "$CHECK_GATE_MAKE_TEST_PYTHON" "$@" ;;
  git) printf 'fixture\n'; exit 0 ;;
  gofmt) name=gofmt ;;
  go) case "$*" in
    'env GOMODCACHE') printf '%s\n' "$d/modcache"; exit 0 ;;
    'env GOPROXY') printf 'off\n'; exit 0 ;;
    'vet ./...') name=vet ;;
    'vet -tags signup_b2_acceptance ./cmd/witself/') name=vet-tagged ;;
    'build ./...') name=build ;;
    'build -o '*'/storetest ./internal/tools/storetest'|'build -o '*'/storealloc ./internal/tools/storealloc')
      if [ "${3##*/}" = storetest ] && [ "${STANDIN_WORKER_PROBE-}" != 1 ]; then exit 0; fi
      # A copy of this script, by builtins alone.
      while IFS= read -r line; do printf '%s\n' "$line"; done <"$0" >"$3" && chmod +x "$3"; exit $? ;;
    'tool -n test2json') printf '%s\n' "$0"; exit 0 ;;
    'test ./... -race -shuffle=on -timeout='*' -covermode=atomic -coverprofile='*)
      name=race
      if [ "${STANDIN_WORKER_PROBE-}" = 1 ]; then
        while [ "$#" -gt 0 ] && [ "$1" != -exec ]; do shift; done
        [ "$#" -ge 2 ] || exit 99
        "$CHECK_GATE_MAKE_TEST_PYTHON" -I -c 'import os, shlex, sys; args = shlex.split(sys.argv[1]); os.execv(args[0], args)' "$2" || exit $?
      fi ;;
    'test ./internal/store -run ^TestImportPeakMemory$ '*) name=proof-import ;;
    'test ./internal/export -run ^TestReadPeakMemory$ '*) name=proof-read ;;
    'test ./internal/store -run ^(TestImportEntryIndexBytes|TestImportStateMemoryPostgres)$ '*) name=proof-state ;;
    'run -exec '*golangci-lint*) name=lint-windows ;;
    'run github.com/golangci/golangci-lint/'*) name=lint-root ;;
    *) printf 'unknown go %s\n' "$*" >>"$d/events"; exit 99 ;;
  esac ;;
  storetest)
    printf '%s\n' "$@" >"$d/runner.args"
    printf '%s' "${WITSELF_TEST_DATABASE_URL-}" >"$d/runner.address"
    while [ "$#" -gt 1 ]; do  # A copy of the parts file, by builtins alone.
      if [ "$1" = -parts ]; then
        while IFS= read -r line; do printf '%s\n' "$line"; done <"$2" >"$d/runner.parts"
      fi
      shift
    done
    exit 0 ;;
  storealloc)  # The allocator: records each call and its directory; fails or holds a call when asked to.
    printf 'storealloc %s\n' "$1" >>"$d/events"
    printf '%s\n' "$3" >"$d/allocation.dir"
    if [ "${STANDIN_ALLOC_FAIL-}" = "$1" ] || [ ! -d "$3" ]; then  # The receipt lives in the directory.
      printf 'store-allocation: FAIL stand-in %s\n' "$1" >&2; exit 1
    fi
    if [ "${STANDIN_WORKER_PROBE-}" = 1 ] && [ "$1" = create ]; then
      printf '%s\n' "$@" >"$d/create.args"
      if [ "$5" != 1 ]; then
        if [ -z "${WITSELF_TEST_DATABASE_URL-}" ]; then
          printf '%s\n' 'store-allocation: FAIL missing WITSELF_TEST_DATABASE_URL' >&2; exit 1
        fi
        : >"$3/allocation"
      fi
    fi
    if [ "${STANDIN_ALLOC_HOLD-}" = "$1" ]; then
      : >"$d/storealloc.held"
      i=0
      while [ ! -e "$d/storealloc.release" ]; do
        i=$((i + 1))
        if [ "$i" -gt 600 ]; then exit 97; fi
        sleep 0.05
      done
    fi
    printf 'storealloc-end %s\n' "$1" >>"$d/events"; exit 0 ;;
  *) name=$1 ;;
esac
wait_for() {
  i=0
  while [ ! -e "$d/$1" ]; do
    i=$((i + 1))
    if [ "$i" -gt 600 ]; then printf 'timeout %s %s\n' "$name" "$1" >>"$d/events"; exit 97; fi
    sleep 0.05
  done
}
printf 'start %s\n' "$name" >>"$d/events"
: >"$d/$name.started"
if [ -n "${STANDIN_HOLDER-}" ] && [ "$name" = race ]; then exec "$CHECK_GATE_MAKE_TEST_PYTHON" -I "$STANDIN_HOLDER" "$d"; fi
if [ -n "${STANDIN_BARRIER-}" ]; then
  case $name in race) wait_for infra.started ;; infra) wait_for race.started ;; esac
  case $name in race|infra) printf 'barrier %s\n' "$name" >>"$d/events" ;; esac
fi
if [ "${STANDIN_HOLD-}" = "$name" ]; then wait_for release; fi
case ${STANDIN_AWAIT-} in "$name":*) wait_for "${STANDIN_AWAIT#*:}" ;; esac
case " ${STANDIN_FAIL-} " in *" $name "*)
  printf 'fail %s\n' "$name" >>"$d/events"; : >"$d/$name.failed"; exit 7 ;;
esac
[ "$name" = gofmt ] || printf '%s ran\n' "$name"  # check reads gofmt's output as the unformatted files.
: >"$d/$name.ended"
printf 'end %s\n' "$name" >>"$d/events"
'''
PARTS = r'''# The lister of the parts of internal/localcell: records each call and can fail for one part. Builtins alone.
printf 'parts %s\n' "$*" >>"$CHECK_GATE_MAKE_TEST_DIR/events"
if [ "${STANDIN_PARTS_FAIL-}" = "$1" ]; then printf 'stand-in parts: FAIL\n' >&2; exit 1; fi
printf '^(TestPart%s)$\n' "$1"
'''
HOLDER = r'''# The held test job: records its process group and any signal that reaches it.
import os
import signal
import sys
import time

d = sys.argv[1]


def record(line):
    with open(os.path.join(d, 'events'), 'a') as events:
        events.write(line + '\n')


def stop(number, _frame):
    record('signal race ' + signal.Signals(number).name[3:])
    time.sleep(0.3)  # As go test waits for its runner to stop: a cleanup that does not wait comes first.
    record('end race')
    os._exit(128 + number)


for number in (signal.SIGHUP, signal.SIGINT, signal.SIGQUIT, signal.SIGTERM):
    signal.signal(number, stop)  # Installed even where the signal was ignored on entry, as Go's Notify is.
record('group race %d' % os.getpgrp())
open(os.path.join(d, 'race.held'), 'w').close()
deadline = time.monotonic() + 30
while time.monotonic() < deadline and not os.path.exists(os.path.join(d, 'release')):
    time.sleep(0.02)
record('end race')
print('race ran')
release = os.path.join(d, 'release')
sys.exit(int(open(release).read() or 0) if os.path.exists(release) else 0)
'''


class Failure(Exception):
    pass


class Interrupted(BaseException):
    pass


def require(condition, text, case):
    if not condition:
        raise Failure(f'{text} ({case})')


def target_block(lines, name):
    starts = [i for i, line in enumerate(lines) if line.startswith(name + ':')]
    if len(starts) != 1:
        raise Failure(f'target {name} not found once in the Makefile')
    end = starts[0] + 1
    while end < len(lines) and (lines[end].startswith('\t') or re.match(r'(ifn?eq|else|endif)\b', lines[end])):
        end += 1
    return starts[0], end


def today(lines):
    """The parent's Makefile rebuilt from the candidate's lines, with nothing of the selection left."""
    lines = list(lines)
    start, end = target_block(lines, 'check')
    selecting = [i for i in range(start + 1, end) if 'CHECK_GATE_' in lines[i]]
    if len(selecting) != len(TODAY):
        raise Failure("the parent's recipe could not be rebuilt from check's three selection lines")
    for index, line in zip(selecting, TODAY):
        lines[index] = line
    first, end = target_block(lines, 'check-go-phase')
    while first > 0 and lines[first - 1].startswith('#'):
        first -= 1
    del lines[first:end + (end < len(lines) and lines[end] == '')]  # With its comment and blank line.
    start = target_block(lines, 'check')[0]
    first = start
    while first > 0 and not lines[first - 1].startswith('\t'):
        first -= 1
    lines[first:start] = ['']  # The selection block, between the recipe before it and check.
    lines = [re.sub(r' check-go-phase(?= |$)', '', line) if line.startswith('.PHONY:') else line for line in lines]
    if any(trace in line for line in lines for trace in TRACES):
        raise Failure('the oracle still holds part of the selection')
    return lines


def stand_in(lines, standin):
    lines = list(lines)
    for name, short in STANDINS.items():
        start, end = target_block(lines, name)
        keep = [lines[end - 1]] if name == 'check-infra' else []
        if name == 'check-infra' and keep != ['\t@echo "check-infra: infra gates green"']:
            raise Failure('check-infra no longer ends with its green line')
        lines[start + 1:end] = ['\t' + shlex.quote(standin) + ' ' + short] + keep
    return lines


def static_scripts(lines):
    start, end = target_block(lines, 'check-static')
    found = [re.fullmatch(r'\tbash scripts/([a-z0-9-]+)\.sh', line) for line in lines[start + 1:end]]
    if not found or None in found:
        raise Failure("check-static's recipe is no longer a list of scripts")
    return [match[1] for match in found]


def make_major(make):
    first = subprocess.run([make, '--version'], stdout=subprocess.PIPE, check=True).stdout.split(b'\n')[0]
    match = re.fullmatch(rb'GNU Make ([0-9]+)[0-9.]*', first)
    return int(match[1]) if match else 0


def patched_make(real, directory):
    """A copy of this host's make whose built-in MAKE_VERSION (origin default) has major 3."""
    first = subprocess.run([real, '--version'], stdout=subprocess.PIPE, check=True).stdout.split(b'\n')[0]
    match = re.fullmatch(rb'GNU Make ([0-9][0-9.]*)', first)
    if not match:
        return None
    version = match[1]
    if int(version.split(b'.')[0]) < 4:
        return real  # This make is already older than 4.
    data = Path(real).read_bytes()
    needle = b'\0' + version + b'\0'
    if data.count(needle) != 1:
        return None
    old = (b'3.81' if len(version) >= 4 else b'3.8').ljust(len(version), b'\0')
    directory.mkdir()
    copy = directory / 'make'
    copy.write_bytes(data.replace(needle, b'\0' + old + b'\0'))
    copy.chmod(0o755)
    report = subprocess.run([str(copy), '--version'], stdout=subprocess.PIPE).stdout
    return str(copy) if report.startswith(b'GNU Make 3.8') else None


class Harness:
    def __init__(self, scratch):
        self.scratch = scratch
        self.tree = scratch / 'tree'
        self.events = scratch / 'run'
        self.standin = scratch / 'standin'
        (self.tree / 'scripts').mkdir(parents=True)
        self.standin.write_text(STANDIN)
        self.standin.chmod(0o755)
        self.holder = scratch / 'holder.py'
        self.holder.write_text(HOLDER)
        shutil.copy2(ROOT / 'scripts' / 'check-gate.py', self.tree / 'scripts' / 'check-gate.py')
        lines = (ROOT / 'Makefile').read_text(encoding='utf-8').replace('\r\n', '\n').split('\n')
        if lines.count('STORE_TEST_WORKERS ?= $(if $(value WITSELF_TEST_DATABASE_URL),2,1)') != 1:
            raise Failure('STORE_TEST_WORKERS must default to 2 with a non-empty test database address and 1 otherwise')
        static = static_scripts(lines)
        scripts = {'check-conflict-markers': 'conflict-markers', 'test-conflict-markers': 'test-conflict-markers'}
        scripts.update((name, name) for name in static)
        for name, short in scripts.items():
            (self.tree / 'scripts' / f'{name}.sh').write_text(f'exec {shlex.quote(str(self.standin))} {short}\n')
        (self.tree / 'scripts' / 'check-store-ledger.sh').write_text('exit 0\n')
        self.parts = self.tree / 'scripts' / 'ci-localcell-tests.sh'
        self.parts.write_text(PARTS)
        self.prefix = ['conflict-markers', 'test-conflict-markers'] + static + [
            'docs', 'cell-secrets', 'backup-image', 'tidy', 'gofmt', 'vet', 'vet-tagged', 'build']
        self.candidate = '\n'.join(stand_in(lines, str(self.standin)))
        self.oracle = '\n'.join(stand_in(today(lines), str(self.standin)))
        for letter in 'nqti':  # A mode appended after make has read the Makefile, then hidden from check.
            wrap = f'include Makefile\nMAKEFLAGS += -{letter}\n'
            (self.tree / f'wrap-{letter}.mk').write_text(wrap)
            (self.tree / f'hide-{letter}.mk').write_text(wrap + 'check: MAKEFLAGS :=\n')
            (self.tree / f'hide-both-{letter}.mk').write_text(wrap + 'check: MAKEFLAGS :=\ncheck: MFLAGS :=\n')
            (scratch / f'inject-{letter}.mk').write_text(f'MAKEFLAGS += -{letter}\n')
        (self.tree / 'wrap-ignore.mk').write_text('include Makefile\n.IGNORE:\n')
        (self.tree / 'wrap-make.mk').write_text('include Makefile\nMAKE = true\n')
        real_path = os.environ.get('PATH', os.defpath)
        self.bin = self.links('bin', {'go': self.standin, 'gofmt': self.standin, 'git': self.standin,
                                      'python3': self.standin})
        self.path = os.pathsep.join([self.bin, real_path])
        fake = self.links('fake', {})
        (Path(fake) / 'uname').write_text('#!/bin/sh\nprintf "Darwin\\n"\n')
        (Path(fake) / 'uname').chmod(0o755)
        self.not_linux = os.pathsep.join([fake, self.path])
        tools = {tool: shutil.which(tool, path=real_path) for tool in ('bash', 'chmod', 'make', 'mktemp', 'rm', 'sleep', 'uname')}
        if None in tools.values():
            raise Failure('a tool the stand-ins need is missing')
        self.make4 = make_major(tools['make']) >= 4
        self.no_python = os.pathsep.join([self.links('nopy-bin', {'go': self.standin, 'gofmt': self.standin,
                                                                  'git': self.standin}),
                                          self.links('nopy-tools', tools)])
        old = patched_make(tools['make'], scratch / 'm381')
        self.old_make = None if old is None else os.pathsep.join([str(Path(old).parent), self.path])
        self.current = None

    def links(self, name, targets):
        directory = self.scratch / name
        directory.mkdir()
        for link, target in targets.items():
            (directory / link).symlink_to(target)
        return str(directory)

    def run(self, makefile, args, extra=None, path=None):
        """One make run in a fresh session; returns (status, output, events)."""
        shutil.rmtree(self.events, ignore_errors=True)
        self.events.mkdir()
        (self.events / 'events').write_bytes(b'')
        (self.tree / 'Makefile').write_text(makefile, encoding='utf-8')
        env = {'PATH': path or self.path, 'LC_ALL': 'C', 'TMPDIR': str(self.events),
               'CHECK_GATE_MAKE_TEST_DIR': str(self.events), 'CHECK_GATE_MAKE_TEST_PYTHON': sys.executable}
        env.update(extra or {})
        output = self.events / 'output'
        # A signal that arrives while make is being started is acted on once the run is recorded,
        # so that the cleanup in main always reaches it.
        SIGNALS['hold'] = True
        try:
            with open(output, 'ab') as sink:
                self.current = subprocess.Popen(['make'] + args, cwd=self.tree, env=env, stdin=subprocess.DEVNULL,
                                                stdout=sink, stderr=sink, start_new_session=True)
        finally:
            SIGNALS['hold'] = False
        if SIGNALS['pending']:
            raise Interrupted(SIGNALS['pending'])
        process = self.current
        deadline = time.monotonic() + 180
        # Wait without reaping: while the leader is a zombie its group number cannot be reused.
        # Elsewhere than Linux the wait reaps instead (the entry calls no os.waitid there), and with_kill then
        # leaves the group alone because the leader's status is already known.
        def exited():
            if sys.platform.startswith('linux'):
                return os.waitid(os.P_PID, process.pid, os.WEXITED | os.WNOWAIT | os.WNOHANG) is not None
            return process.poll() is not None
        while not exited():
            if time.monotonic() > deadline:
                with_kill(process)
                raise Failure(f'make {" ".join(args)} did not finish')
            time.sleep(0.02)
        left = [pid for pid in group_members(process.pid) if pid != process.pid]
        if left or not sys.platform.startswith('linux'):  # Without /proc, stop the group unseen.
            with_kill(process)
        process.wait()
        self.current = None
        if left:
            raise Failure(f'a process outlived make {" ".join(args)}')
        return process.returncode, output.read_bytes(), (self.events / 'events').read_text()

    def signalled(self, args, action, ignore_int=False, wait=4.0):
        """One candidate run whose race step holds; then the action: ('release',), or a signal to the
        run's process group, ('group', number). Returns whether make ended within wait seconds,
        its status, output and events, its pid, and what of its session was left after it."""
        shutil.rmtree(self.events, ignore_errors=True)
        self.events.mkdir()
        (self.events / 'events').write_bytes(b'')
        (self.tree / 'Makefile').write_text(self.candidate, encoding='utf-8')
        env = {'PATH': self.path, 'LC_ALL': 'C', 'TMPDIR': str(self.events),
               'CHECK_GATE_MAKE_TEST_DIR': str(self.events), 'CHECK_GATE_MAKE_TEST_PYTHON': sys.executable,
               'STANDIN_HOLDER': str(self.holder)}
        output = self.events / 'output'
        ignore = (lambda: signal.signal(signal.SIGINT, signal.SIG_IGN)) if ignore_int else None
        SIGNALS['hold'] = True
        try:
            with open(output, 'ab') as sink:
                self.current = subprocess.Popen(['make'] + args, cwd=self.tree, env=env, stdin=subprocess.DEVNULL,
                                                stdout=sink, stderr=sink, start_new_session=True,
                                                preexec_fn=ignore)
        finally:
            SIGNALS['hold'] = False
        if SIGNALS['pending']:
            raise Interrupted(SIGNALS['pending'])
        process = self.current

        def exited():  # Without reaping, as in run: the leader's numbers stay ours.
            return os.waitid(os.P_PID, process.pid, os.WEXITED | os.WNOWAIT | os.WNOHANG) is not None
        try:
            deadline = time.monotonic() + 60
            while not (self.events / 'race.held').exists():
                if exited() or time.monotonic() > deadline:
                    raise Failure(f'the held test job did not start (make {" ".join(args)})')
                time.sleep(0.02)
            if action[0] == 'release':
                (self.events / 'release').write_bytes(b'')
            else:
                os.killpg(process.pid, action[1])
            acted = time.monotonic()
            while not exited() and time.monotonic() < acted + wait:
                time.sleep(0.02)
            ended = exited()
            left = []
            settle = time.monotonic() + 1  # What a signalled run leaves is looked at for a second after it.
            while time.monotonic() < settle:
                left = [pid for pid, _, _ in session_members(process.pid) if pid != process.pid]
                if not left:
                    break
                time.sleep(0.02)
        finally:
            stop_session(process)
            self.current = None
            kept_directory(self.events)
        return ended, process.returncode, output.read_bytes(), (self.events / 'events').read_text(), process.pid, left

    def allocated(self, workers, action, extra=None, wait=15.0):
        """One candidate run with the allocator's stand-in, whose race step holds unless the allocation
        fails before it; then the action: None waits for the end, ('release', status) ends the test job
        with that status, ('shell', number) signals the recipe's shell alone while the job runs on, and
        ('drop', number) ends the job and signals the run's process group while the allocator's drop
        holds. Returns whether make ended within wait seconds of the action, its status, output and
        events, the seconds from the action to its end, the allocation's directory and whether it was
        left in place, and what of its session was left after it. A kept directory is removed here."""
        shutil.rmtree(self.events, ignore_errors=True)
        self.events.mkdir()
        (self.events / 'events').write_bytes(b'')
        (self.tree / 'Makefile').write_text(self.candidate, encoding='utf-8')
        env = {'PATH': self.path, 'LC_ALL': 'C', 'TMPDIR': str(self.events),
               'CHECK_GATE_MAKE_TEST_DIR': str(self.events), 'CHECK_GATE_MAKE_TEST_PYTHON': sys.executable,
               'STANDIN_HOLDER': str(self.holder)}
        env.update(extra or {})
        output = self.events / 'output'
        SIGNALS['hold'] = True
        try:
            with open(output, 'ab') as sink:
                self.current = subprocess.Popen(['make', 'check-go-phase', f'STORE_TEST_WORKERS={workers}'],
                                                cwd=self.tree, env=env, stdin=subprocess.DEVNULL, stdout=sink,
                                                stderr=sink, start_new_session=True)
        finally:
            SIGNALS['hold'] = False
        if SIGNALS['pending']:
            raise Interrupted(SIGNALS['pending'])
        process = self.current

        def exited():  # Without reaping, as in run: the leader's numbers stay ours.
            return os.waitid(os.P_PID, process.pid, os.WEXITED | os.WNOWAIT | os.WNOHANG) is not None

        def until(name):
            deadline = time.monotonic() + 60
            while not (self.events / name).exists():
                if exited() or time.monotonic() > deadline:
                    raise Failure(f'{name} did not appear (make check-go-phase on {workers} workers)')
                time.sleep(0.02)

        def release(status):  # Renamed into place, so that the held job never reads it half written.
            (self.events / 'release.part').write_text(str(status))
            os.rename(self.events / 'release.part', self.events / 'release')
        try:
            if action is not None:
                until('race.held')
            if action is None:
                pass
            elif action[0] == 'release':
                release(action[1])
            elif action[0] == 'shell':
                shells = [pid for pid, parent, name in session_members(process.pid)
                          if parent == process.pid and name == 'bash']
                if len(shells) != 1:
                    raise Failure(f'the recipe shell was not found ({len(shells)} candidates)')
                os.kill(shells[0], action[1])
            else:
                release(0)
                until('storealloc.held')
                os.killpg(process.pid, action[1])
                time.sleep(0.3)  # The drop holds on past the signal, which reaches make and the shell first.
                (self.events / 'storealloc.release').write_bytes(b'')
            acted = time.monotonic()
            while not exited() and time.monotonic() < acted + wait:
                time.sleep(0.02)
            ended, took = exited(), time.monotonic() - acted
            left = []
            settle = time.monotonic() + 1
            while time.monotonic() < settle:
                left = [pid for pid, _, _ in session_members(process.pid) if pid != process.pid]
                if not left:
                    break
                time.sleep(0.02)
        finally:
            stop_session(process)
            self.current = None
            directory, kept = kept_directory(self.events)
        return (ended, process.returncode, output.read_bytes().decode('utf-8', 'replace'),
                (self.events / 'events').read_text(), took, directory, kept, left)


def kept_directory(events):
    """The allocation's directory the stand-in was given, and whether the run left it; a left one is removed."""
    named = events / 'allocation.dir'
    directory = Path(named.read_text().strip()) if named.exists() else None
    kept = directory is not None and directory.is_dir()
    if kept and directory.name.startswith('witself-check-go.'):
        shutil.rmtree(directory, ignore_errors=True)
    return directory, kept


def session_members(sid):
    """(pid, parent, name) of every live process of a session: a job in a group of its own included."""
    members = []
    for entry in os.listdir('/proc'):
        if entry.isdigit():
            try:
                stat = Path(f'/proc/{entry}/stat').read_bytes()
            except OSError:
                continue
            head, tail = stat.rsplit(b')', 1)
            fields = tail.split()
            if int(fields[3]) == sid and fields[0] != b'Z':
                members.append((int(entry), int(fields[1]), head.split(b'(', 1)[1].decode('utf-8', 'replace')))
    return members


def stop_session(process):
    """Stop what is left of one signalled run, its own session only, and reap its make."""
    for _ in range(100):
        rest = [pid for pid, _, _ in session_members(process.pid) if pid != process.pid]
        if not rest:
            break
        for pid in rest:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        time.sleep(0.05)
    if process.returncode is None:
        if os.waitid(os.P_PID, process.pid, os.WEXITED | os.WNOWAIT | os.WNOHANG) is None:
            process.kill()
        process.wait()


def with_kill(process):
    """Stop what is left of one run and reap it. Its leader is still unreaped, so the group is ours."""
    if process.returncode is None:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            # Darwin answers EPERM, not ESRCH, for a group whose members have all exited.
            pass
        process.wait()


def group_members(pgid):
    if not sys.platform.startswith('linux'):
        return []
    members = []
    for entry in os.listdir('/proc'):
        if entry.isdigit():
            try:
                stat = Path(f'/proc/{entry}/stat').read_bytes()
            except OSError:
                continue
            fields = stat.rsplit(b')', 1)[1].split()
            if int(fields[2]) == pgid and fields[0] != b'Z':
                members.append(int(entry))
    return members


def parse(events):
    return [tuple(line.split(' ', 1)) for line in events.splitlines()]


def starts(events):
    return [name for kind, name in parse(events) if kind == 'start']


def quiet_when_running(events, case):
    running = set()
    for kind, name in parse(events):
        if kind == 'start' and name in PROOFS:
            require(not running, 'a memory proof started beside or before a side', case)
        if kind == 'start':
            running.add(name)
        elif kind == 'end':
            running.discard(name)


def greens(output, case, infra, check):
    """Each green line the owner's wrapper reads appears whole, as often as expected (None: at most once)."""
    lines = output.decode('utf-8', 'replace').split('\n')
    for green, count in ((INFRA_GREEN, infra), (GREEN, check)):
        whole, parts = lines.count(green), sum(green in line for line in lines)
        require(whole == parts and (whole == count or count is None and whole <= 1),
                'a green line is missing, doubled or not whole', case)
    if check:  # The last line, but for make's own directory footer at a nested level.
        rest = [line for line in lines if line and not re.match(r'make\[[0-9]+\]: Leaving directory ', line)]
        require(rest[-1:] == [GREEN] and lines[-1] == '', 'a green line is missing, doubled or not whole', case)


def first_difference(left, right):
    for a, b in zip(left.split(b'\n'), right.split(b'\n')):
        if a != b:
            return ' / '.join('<dropped>' if PRIVATE.search(x.decode('utf-8', 'replace')) else
                              x.decode('utf-8', 'replace')[:120] for x in (a, b))
    return 'lengths differ'


def same(h, case, args, extra=None, path=None, oracle_args=None, whole=False, nothing=False):
    """The candidate run equals the parent's recipe plus check-static's fifth line: status, output and steps."""
    mine = h.run(h.candidate, args, extra, path)
    today_run = h.run(h.oracle, args if oracle_args is None else oracle_args, extra, path)
    if whole:  # A real run of the parent's recipe: green, every step once, check-infra last.
        require(today_run[0] == 0 and starts(today_run[2]) == h.prefix + GO + PROOFS + TAIL + ['infra'],
                "today's recipe did not run whole", case)
        greens(today_run[1], case, 1, 1)
    if nothing:
        require(today_run[2] == '', "today's recipe started a step in a mode that runs nothing", case)
    # make names a failed line by its number in the Makefile, which the removed block shifts.
    numbers = [(run[0], re.sub(rb'\[Makefile:[0-9]+: ', b'[Makefile: ', run[1]), run[2]) for run in (mine, today_run)]
    if numbers[0] != numbers[1]:
        what = 'status' if mine[0] != today_run[0] else 'output' if numbers[0][1] != numbers[1][1] else 'steps'
        detail = first_difference(numbers[0][1], numbers[1][1]) if what == 'output' else what
        raise Failure(f'{SAME} ({case}: {detail})')
    require(CALL not in mine[2], SAME, case + ': the script ran')
    return mine


def overlap_cases(h):
    case = 'default'
    status, output, events = h.run(h.candidate, ['check'], {'STANDIN_BARRIER': '1', 'STANDIN_AWAIT': 'race:infra.ended'})
    require(status == 0 and events.count(CALL) == 1, 'default check did not run the script once', case)
    steps = h.prefix + GO + PROOFS + TAIL + ['infra']
    require(sorted(starts(events)) == sorted(steps) and
            sorted(n for k, n in parse(events) if k == 'end') == sorted(steps),
            'a step did not run exactly once', case)
    require(('barrier', 'race') in parse(events) and ('barrier', 'infra') in parse(events) and 'timeout' not in events,
            'the two sides did not overlap', case)
    require([n for n in starts(events) if n != 'infra'] == h.prefix + GO + PROOFS + TAIL and
            starts(events).index('infra') > starts(events).index('build'), 'the steps ran out of order', case)
    quiet_when_running(events, case)
    text = output.decode('utf-8', 'replace').split('\n')
    require('race ran' in text and 'infra ran' in text and text.index('race ran') < text.index('infra ran'),
            'the Go phase did not precede the replayed check-infra', case)
    require(sum(bool(re.fullmatch(r'check-gate: check-go-phase [0-9]+s, check-infra [0-9]+s', x)) for x in text) == 1,
            'the script did not print its one duration line', case)
    greens(output, case, 1, 1)

    case = 'failing Go phase'
    status, output, events = h.run(h.candidate, ['check'], {'STANDIN_BARRIER': '1', 'STANDIN_FAIL': 'race',
                                                           'STANDIN_HOLD': 'infra'})
    require(status != 0 and ('fail', 'race') in parse(events) and ('end', 'infra') not in parse(events) and
            not set(PROOFS) & set(starts(events)) and
            'check-gate: stopping check-infra after check-go-phase failed' in output.decode(),
            'a failing Go phase did not fail check', case)
    greens(output, case, 0, 0)
    status, output, events = h.run(h.candidate, ['check'], {'STANDIN_FAIL': 'stream'})
    require(status != 0 and 'race' not in starts(events) and not set(PROOFS) & set(starts(events)),
            'a failing Go phase did not fail check', 'failing stream check')
    greens(output, 'failing stream check', None, 0)

    case = 'failing check-infra'
    status, output, events = h.run(h.candidate, ['check'], {'STANDIN_BARRIER': '1', 'STANDIN_FAIL': 'infra',
                                                           'STANDIN_AWAIT': 'race:infra.failed'})
    require(status != 0 and ('end', 'race') in parse(events) and ('fail', 'infra') in parse(events) and
            not set(PROOFS) & set(starts(events)), 'a failing check-infra did not fail check', case)
    greens(output, case, 0, 0)

    case = 'a file named check-go-phase, the root race failing'
    (h.tree / 'check-go-phase').write_bytes(b'')
    try:
        status, output, events = h.run(h.candidate, ['check'], {'STANDIN_FAIL': 'race'})
    finally:
        (h.tree / 'check-go-phase').unlink()
    require(status != 0 and events.count(CALL) == 1 and ('fail', 'race') in parse(events),
            'a file named check-go-phase let check skip its Go phase', case)
    greens(output, case, None, 0)

    case = '-j2'
    status, output, events = h.run(h.candidate, ['-j2', 'check'])
    order = starts(events)
    require(status == 0 and events.count(CALL) == 1 and output.decode().split('\n').count(SERIAL_LINE) == 1 and
            order == h.prefix + GO + ['infra'] + PROOFS + TAIL and
            parse(events).index(('end', 'race')) < parse(events).index(('start', 'infra')),
            "-j2 did not take the script's one-after-the-other path", case)
    quiet_when_running(events, case)
    greens(output, case, 1, 1)

    case = 'reached as make check-local reaches it (level 1, through a process that is not make)'
    status, output, events = h.run(h.candidate, ['check'], {'STANDIN_BARRIER': '1', 'MAKEFLAGS': 'w', 'MAKELEVEL': '1'})
    require(status == 0 and events.count(CALL) == 1 and ('barrier', 'race') in parse(events),
            'default check did not run the script once', case)
    greens(output, case, 1, 1)

    case = '-k, with the Go-phase variables set on the command line'
    status, output, events = h.run(h.candidate, ['-k', 'check', 'CHECK_GO_RACE=true', 'CHECK_GO_STREAM=true'],
                                   {'STANDIN_BARRIER': '1'})
    require(status == 0 and events.count(CALL) == 1 and ('barrier', 'race') in parse(events) and
            starts(events).count('stream') == 1, '-k did not overlap the two sides', case)
    greens(output, case, 1, 1)


def late_modes(h):
    """A mode added after make has read the Makefile is read again where check's recipe is expanded."""
    ways = [('a MAKEFILES entry, beside -k',
             lambda m: (['-k', 'check'], {'MAKEFILES': str(h.scratch / f'inject-{m}.mk')})),
            ('a wrapper makefile that appends it', lambda m: (['-f', f'wrap-{m}.mk', 'check'], None)),
            ('--eval on the command line', lambda m: ([f'--eval=MAKEFLAGS+=-{m}', 'check'], None)),
            ('--eval inside MAKEFLAGS', lambda m: (['check'], {'MAKEFLAGS': f'--eval=MAKEFLAGS+=-{m}'})),
            ('--eval inside GNUMAKEFLAGS', lambda m: (['check'], {'GNUMAKEFLAGS': f'--eval=MAKEFLAGS+=-{m}'}))]
    for label, way in ways:
        for mode in 'nqti':
            args, extra = way(mode)
            same(h, f'-{mode} through {label}', args, extra, whole=mode == 'i', nothing=mode != 'i')
    same(h, '.IGNORE in a wrapper makefile', ['-f', 'wrap-ignore.mk', 'check'], whole=True)
    for mode in 'nqti':  # check's own MAKEFLAGS, or both flag variables, emptied for its recipe.
        same(h, f'-{mode} appended by a wrapper that empties MAKEFLAGS for check', ['-f', f'hide-{mode}.mk', 'check'])
        same(h, f'-{mode} appended by a wrapper that empties both for check', ['-f', f'hide-both-{mode}.mk', 'check'])
    same(h, 'MAKEFLAGS emptied by --eval', ['-n', '--eval=MAKEFLAGS:=', 'check'], nothing=True)


def serial_cases(h, skipped):
    for mode in ('-n', '-q', '-t', '-i'):
        same(h, f'make {mode} check', [mode, 'check'], whole=mode == '-i', nothing=mode != '-i')
    same(h, 'make -n check CHECK_INFRA_SERIAL=1', ['-n', 'check', 'CHECK_INFRA_SERIAL=1'], oracle_args=['-n', 'check'],
         nothing=True)
    same(h, 'CHECK_INFRA_SERIAL=1 on the command line', ['check', 'CHECK_INFRA_SERIAL=1'], oracle_args=['check'],
         whole=True)
    same(h, 'CHECK_INFRA_SERIAL=1 in the environment', ['check'], {'CHECK_INFRA_SERIAL': '1'}, whole=True)
    # The switch is any non-empty value, as the guide says, not the literal 1.
    for value in ('0', 'false', 'yes'):
        same(h, f'CHECK_INFRA_SERIAL={value} in the environment', ['check'], {'CHECK_INFRA_SERIAL': value}, whole=True)
    same(h, 'the selection variables set beside the switch',
         ['check', 'CHECK_GATE_OVERLAP=1', 'CHECK_GATE_SERIAL=', 'CHECK_GATE_NOW=', 'CHECK_INFRA_SERIAL=1'],
         oracle_args=['check'], whole=True)
    same(h, 'flag variables replaced on the command line', ['-n', 'check', 'MAKEFLAGS=', 'MFLAGS='])
    if h.make4:
        late_modes(h)
    else:  # Older makes select the serial recipe by their version alone.
        skip(skipped, 'rows that need GNU make 4')
    # MAKE must be make's own: one from elsewhere gives the parent's recipe, where the race is a direct line.
    for case, args, extra in (('MAKE in the environment', ['check'], {'MAKE': 'true'}),
                              ('MAKE on the command line', ['check', 'MAKE=true'], {}),
                              ('MAKE in the environment under -e', ['-e', 'check'], {'MAKE': 'true'}),
                              ('MAKE set by a wrapper makefile', ['-f', 'wrap-make.mk', 'check'], {})):
        case += ', the root race failing'
        status, output, _ = same(h, case, args, dict(extra, STANDIN_FAIL='race'))
        require(status != 0 and GREEN.encode() not in output, 'a MAKE of its own let check pass a failing race', case)
    same(h, 'make -e check', ['-e', 'check'], whole=True)
    # A failing side in a serial shape: red, no green line, nothing after it started.
    for step, later in (('stream', ['race'] + PROOFS + TAIL + ['infra']), ('race', PROOFS + TAIL + ['infra']),
                        ('infra', [])):
        case = f'serial shape, {step} failing'
        status, output, events = same(h, case, ['check', 'CHECK_INFRA_SERIAL=1'], {'STANDIN_FAIL': step},
                                      oracle_args=['check'])
        require(status != 0 and ('fail', step) in parse(events) and not set(later) & set(starts(events)),
                'a failing step in a serial shape did not stop check', case)
        greens(output, case, 0, 0)
    for label, path in (('uname reports Darwin', h.not_linux), ('no python3 on the path', h.no_python),
                        ('make reports version 3.8x', h.old_make)):
        if path is None:
            skip(skipped, 'make 3.8x case')
            continue
        same(h, f'make -n check, {label}', ['-n', 'check'], path=path, nothing=True)
        same(h, f'make check, {label}', ['check'], path=path, whole=True)
    if h.old_make:
        same(h, 'make reports version 3.8x, MAKE_VERSION=4.3 on the command line', ['check', 'MAKE_VERSION=4.3'],
             path=h.old_make, whole=True)


def signal_cases(h):
    """What the second look at the allocator piece found (STORE-TIME-2E-RC2), without a terminal: the test
    job stays in the run's process group, so the group's signals reach it, and the cleanup follows its end."""
    failures = []

    def row(case, condition, text):
        if not condition:
            failures.append(f'{text} ({case})')
    args = ['check-go-phase']
    case = 'the held test job released'
    ended, status, _, events, pid, left = h.signalled(args, ('release',))
    groups = [name for kind, name in parse(events) if kind == 'group']
    row(case, ended and status == 0 and groups == [f'race {pid}'] and not left,
        "the test job did not run in the process group of make and the recipe shell")
    case = "SIGHUP to the run's process group, two workers"  # With one worker nothing is allocated or waited for.
    ended, status, _, events, _, left = h.signalled(args + ['STORE_TEST_WORKERS=2'], ('group', signal.SIGHUP))
    steps = parse(events)
    ends = [i for i, step in enumerate(steps) if step == ('end', 'race')]
    drops = [i for i, step in enumerate(steps) if step == ('storealloc', 'drop')]
    # A line with the allocator drops once, after the job's end; one without it never drops.
    dropped = len(drops) == 1 and ends and drops[0] > ends[0] if ('storealloc', 'create') in steps else not drops
    row(case, ended and status != 0 and ('signal', 'race HUP') in steps and not left and dropped,
        "a hang-up of the run's group did not end the test job before the cleanup")
    case = "SIGQUIT to the run's process group"
    ended, status, _, events, _, left = h.signalled(args, ('group', signal.SIGQUIT))
    row(case, ended and status != 0 and ('signal', 'race QUIT') in parse(events) and not left,
        "a quit signal to the run's group did not reach the test job")
    case = "SIGINT to the run's process group, make started with SIGINT ignored"
    ended, status, _, events, _, left = h.signalled(args, ('group', signal.SIGINT), ignore_int=True)
    row(case, ended and status != 0 and ('signal', 'race INT') in parse(events) and not left,
        'an interrupt of a run started with SIGINT ignored did not reach the test job')
    if failures:
        raise Failure('; '.join(failures))


def allocation_cases(h):
    """The several-workers logic of the recipe pinned by behaviour (ruling T110), with the allocator's
    stand-in on two workers: the drop runs after the test job has ended and before the directory is
    removed; a failed drop or create fails the gate; a signal to the shell alone while the job runs on
    keeps the allocation after about five seconds and never drops under the job; a signal to the run's
    group while the drop runs does not stop it. One row holds the one-worker recipe to its old cleanup."""
    failures = []

    def row(case, condition, text):
        if not condition:
            failures.append(f'{text} ({case})')

    def kept_line(output, directory=None):  # A line of its own: make echoes the recipe, which holds its text.
        if directory is None:
            return re.search(r'^store-allocation: cleanup kept ', output, re.M) is not None
        return f'\nstore-allocation: cleanup kept {directory}\n' in '\n' + output

    def order(steps, first, then):  # Both happened, the first before the second.
        return first in steps and then in steps and steps.index(first) < steps.index(then)
    created, dropped, ended_race = ('storealloc', 'create'), ('storealloc', 'drop'), ('end', 'race')
    gone = ('storealloc-end', 'drop')

    case = 'two workers, a normal end'
    ended, status, output, events, _, directory, kept, left = h.allocated(2, ('release', 0))
    steps = parse(events)
    row(case, ended and status == 0 and order(steps, created, ('start', 'race')) and
        order(steps, ended_race, dropped) and gone in steps and directory is not None and not kept and
        not kept_line(output) and not left,
        'a normal end did not drop after the test job had ended and before the directory was removed')

    case = 'two workers, a failing test'
    ended, status, output, events, _, directory, kept, left = h.allocated(2, ('release', 3))
    steps = parse(events)
    row(case, ended and status != 0 and re.search(r'\] Error 3$', output, re.M) and
        order(steps, ended_race, dropped) and gone in steps and directory is not None and not kept and
        not kept_line(output) and not left,
        "a failing test did not drop after the test job had ended, or its status was not the recipe's")

    case = 'two workers, the drop fails after a normal end'
    ended, status, output, events, _, directory, kept, left = h.allocated(2, ('release', 0),
                                                                          {'STANDIN_ALLOC_FAIL': 'drop'})
    steps = parse(events)
    row(case, ended and status != 0 and re.search(r'\] Error 1$', output, re.M) and
        order(steps, ended_race, dropped) and gone not in steps and kept and kept_line(output, directory) and
        not left,
        'a failed drop after a normal end did not fail the gate with the kept line and the directory kept')

    case = 'two workers, the drop fails after a failing test'
    ended, status, output, events, _, directory, kept, left = h.allocated(2, ('release', 3),
                                                                          {'STANDIN_ALLOC_FAIL': 'drop'})
    steps = parse(events)
    row(case, ended and status != 0 and re.search(r'\] Error 3$', output, re.M) and
        order(steps, ended_race, dropped) and gone not in steps and kept and kept_line(output, directory) and
        not left,
        "a failed drop after a failing test did not keep the test's status, the kept line and the directory")

    case = 'two workers, the create fails'
    ended, status, output, events, _, directory, kept, left = h.allocated(2, None, {'STANDIN_ALLOC_FAIL': 'create'})
    steps = parse(events)
    row(case, ended and status != 0 and created in steps and ('start', 'race') not in steps and
        '\nstore-allocation: FAIL stand-in create\n' in '\n' + output and gone in steps and not kept and not left,
        'a failed create did not fail the gate before any test ran and drop what it had reserved')

    # The shell alone: the job runs on, so the recipe waits for it a bounded time, then keeps the allocation.
    for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP, signal.SIGUSR1):
        name = signal.Signals(number).name
        case = f'two workers, {name} to the recipe shell alone while the test job runs on'
        ended, status, output, events, took, directory, kept, left = h.allocated(2, ('shell', number))
        steps = parse(events)
        if number == signal.SIGUSR1:  # Not trapped: bash runs the exit trap, then dies of it.
            text = ('a signal the recipe does not trap, sent to the shell alone while the job ran on, '
                    'did not keep the allocation in the exit trap without a drop')
        else:
            text = ('a signal to the shell alone while the job ran on did not keep the allocation with its '
                    "line, without a drop, and end with the signal's status")
        row(case, ended and status != 0 and signal.strsignal(number) in output and dropped not in steps and
            ended_race not in steps and kept and kept_line(output, directory) and left, text)
        row(case, ended and 4.0 <= took < 10.0,
            f'the recipe did not give up on the running test job after about five seconds '
            f'({"after %.1f s" % took if ended else "not within %d s" % 15})')

    case = "two workers, a signal to the run's process group while the drop runs"
    for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        name = signal.Signals(number).name
        ended, status, output, events, _, directory, kept, left = h.allocated(2, ('drop', number),
                                                                              {'STANDIN_ALLOC_HOLD': 'drop'})
        steps = parse(events)
        row(f'{case}: {name}', ended and status != 0 and order(steps, ended_race, dropped) and gone in steps and
            directory is not None and not kept and not kept_line(output) and not left,
            f"{name} to the run's group while the drop ran stopped the drop")

    case = 'one worker, SIGINT to the recipe shell alone while the test job runs on'
    ended, status, output, events, took, directory, kept, left = h.allocated(1, ('shell', signal.SIGINT))
    row(case, ended and took < 3.0 and status != 0 and signal.strsignal(signal.SIGINT) in output and
        directory is not None and not kept and not kept_line(output) and left,
        'with one worker a signal to the shell alone did not remove the directory at once, as before the allocator')
    if failures:
        raise Failure('; '.join(failures))


def worker_default_cases(h):
    marker = h.scratch / 'expanded-address'
    literal_address = f'fixture$# \\ $(shell touch {shlex.quote(str(marker))})'
    cases = (
        ('address defaults to two workers', 'fixture-address', [], {}, 2),
        ('no address defaults to one worker', None, [], {}, 1),
        ('command-line one overrides the address default', 'fixture-address', ['STORE_TEST_WORKERS=1'], {}, 1),
        ('environment three overrides the address default', 'fixture-address', [], {'STORE_TEST_WORKERS': '3'}, 3),
        ('command-line two without an address reaches create', None, ['STORE_TEST_WORKERS=2'], {}, 2),
        ('literal make syntax in the address still defaults to two', literal_address, [], {}, 2),
    )
    for case, address, args, worker_env, workers in cases:
        extra = dict(worker_env, STANDIN_WORKER_PROBE='1')
        if address is not None:
            extra['WITSELF_TEST_DATABASE_URL'] = address
        status, output, _ = h.run(h.candidate, ['-s', 'check-go-phase', *args], extra)
        require(not marker.exists(), 'make executed the address text', case)

        create_args = h.events / 'create.args'
        require(create_args.is_file(), 'the gate did not call the allocator', case)
        create = create_args.read_text().splitlines()
        worker_args = ['-workers', str(workers)]
        require(create[:2] == ['create', '-dir'] and create[3:] == worker_args,
                f'create did not receive {workers} worker(s)', case)
        directory = Path(create[2])
        require(not directory.exists(), 'the gate left the allocation directory behind', case)

        runner_args = h.events / 'runner.args'
        if address is None and workers > 1:
            require(status != 0 and not runner_args.exists() and
                    b'store-allocation: FAIL missing WITSELF_TEST_DATABASE_URL' in output.splitlines(),
                    'create did not refuse the missing address before the runner started', case)
        else:
            require(status == 0 and runner_args.is_file(), 'the gate did not run the store runner successfully', case)
            allocation_args = ['-allocation', str(directory / 'allocation')] if workers > 1 else []
            runner = runner_args.read_text().splitlines()
            parts_args = ['-parts', str(directory / 'localcell-parts')]
            require(runner[:1] == ['-converter'] and runner[2:] == worker_args + allocation_args + parts_args,
                    f'the runner did not receive {workers} worker(s) and the expected allocation and parts arguments', case)
            require((h.events / 'runner.address').read_bytes() == (address or '').encode(),
                    'the test job received a changed database address', case)


def parts_cases(h):
    """LOCALCELL_TEST_PARTS: who lists the parts, when, and what the runner gets of them."""
    created = ('storealloc', 'create')

    def go_phase(args=(), extra=None):
        status, output, events = h.run(h.candidate, ['-s', 'check-go-phase', *args],
                                       dict(extra or {}, STANDIN_WORKER_PROBE='1'))
        directory = Path((h.events / 'allocation.dir').read_text().strip())  # The drop names it too.
        runner = h.events / 'runner.args'
        return status, output.decode().splitlines(), parse(events), directory, runner.exists() and runner.read_text().splitlines()

    case = 'four parts by default'
    status, _, steps, directory, runner = go_phase()
    require(status == 0 and runner, 'the gate did not run the store runner successfully', case)
    require([step for step in steps if step[0] == 'parts' or step == created] ==
            [('parts', f'{part} 4') for part in range(1, 5)] + [created],
            'the parts were not listed in order, once each, before the allocation was created', case)
    require(runner[-2:] == ['-parts', str(directory / 'localcell-parts')], 'the runner did not receive the parts file', case)
    require((h.events / 'runner.parts').read_text() == ''.join(f'^(TestPart{part})$\n' for part in range(1, 5)),
            'the parts file does not hold the four patterns in order', case)

    for case, args, extra in (('one part on the command line', ['LOCALCELL_TEST_PARTS=1'], {}),
                              ('one part in the environment', [], {'LOCALCELL_TEST_PARTS': '1'})):
        status, _, steps, _, runner = go_phase(args, extra)
        require(status == 0 and runner, 'the gate did not run the store runner successfully', case)
        require('parts' not in [kind for kind, _ in steps] and runner[:1] == ['-converter'] and runner[2:] == ['-workers', '1'],
                "one part did not give the runner the arguments of a gate without parts", case)

    def refused(case, sentence, args=(), extra=None):
        status, output, steps, directory, _ = go_phase(args, extra)
        require(status != 0 and ('start', 'race') not in steps and created not in steps,
                'the gate went on after the parts could not be listed', case)
        require(sentence in output, 'the lister did not say why', case)
        require(not directory.exists(), 'the gate left its directory behind', case)

    refused('the lister fails for part 2', 'stand-in parts: FAIL', extra={'STANDIN_PARTS_FAIL': '2'})
    shutil.copy2(ROOT / 'scripts' / 'ci-localcell-tests.sh', h.parts)  # It refuses these before it calls go.
    for number in ('0', '', 'abc'):
        refused(f'LOCALCELL_TEST_PARTS={number}', 'ci-localcell-tests: FAIL PART and OF are plain numbers from 1 to 9999',
                [f'LOCALCELL_TEST_PARTS={number}'])
    h.parts.write_text(PARTS)


def skip(skipped, what):
    if what not in skipped:
        skipped.append(what)


def main():
    scratch = Path(tempfile.mkdtemp(prefix='check-gate-make-'))
    harness, status = None, 1
    try:
        harness = Harness(scratch)
        skipped = []
        worker_default_cases(harness)
        parts_cases(harness)
        serial_cases(harness, skipped)
        if sys.platform.startswith('linux') and harness.make4:
            overlap_cases(harness)
        else:
            skipped.insert(0, 'overlap cases')
        if sys.platform.startswith('linux'):  # The rows read /proc.
            failures = []
            for cases in (signal_cases, allocation_cases):  # Both run, so that a failure names every row.
                try:
                    cases(harness)
                except Failure as error:
                    failures.append(str(error))
            if failures:
                raise Failure('; '.join(failures))
        else:
            skip(skipped, 'signal cases')
            skip(skipped, 'allocation cases')
        print('check-gate make test: complete' + (f' (not run here: {", ".join(skipped)})' if skipped else ''))
        status = 0
    except Failure as error:
        print(f'check-gate make test: {error}', file=sys.stderr)
    except Interrupted as interruption:
        status = 128 + interruption.args[0]
    finally:
        SIGNALS['hold'] = True  # A later signal cannot cut the cleanup short; it sets the status below.
        if harness is not None and harness.current is not None:
            with_kill(harness.current)
        shutil.rmtree(scratch, ignore_errors=True)
    return 128 + SIGNALS['pending'] if SIGNALS['pending'] and status < 128 else status


def interrupt(number, _frame):
    if SIGNALS['hold']:
        SIGNALS['pending'] = SIGNALS['pending'] or number
        return
    raise Interrupted(number)


if __name__ == '__main__':
    for sig in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, interrupt)
    sys.exit(main())
