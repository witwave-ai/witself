"""Exercise the gate through make. Fixtures only inherit an explicit test environment."""
import ast
import contextlib
import importlib.util
import json
import os
from pathlib import Path
import re
import select
import shutil
import signal
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
GATE = HERE.parent / 'check-gate.py'
MAKE = shutil.which('make')
CLI = [sys.executable, '-B', str(GATE), MAKE]
BASE = {'PATH': os.pathsep.join([str(Path(sys.executable).parent), os.defpath]), 'LC_ALL': 'C'}
SERIAL = b'check-gate: running serially (switch, job limit or unavailable kernel support)\n'
SUMMARY = rb'check-gate: a [0-9]+s, b [0-9]+s\n'
FAULT = b'check-gate: runner fault\n'


# GNU make normalizes some switches before a nested recipe sees them. Also
# exercise the spellings as originally supplied in each flags variable.
NO_EXEC = ("--dry-run", "--just-print", "--recon", "--question", "--touch",
           "--dry-r", "--just-p", "--rec", "--tou", "--q")
JOB_LIMIT = ("--jobs=2", "--max-load=2", "--load-average=2", "--jobserver-auth=3,4",
             "--jobserver-fds=3,4", "--max-l=2", "--jobserver-f=3,4")
HARMLESS = ("--no-print-directory", "--print-directory", "--quiet", "--silent",
            "--keep-going", "--trace", "--output-sync=target",
            '-Otarget', '-Oline', '-Orecurse', '-Onone', 'w -Otarget',
            'ks -Oline --warn-undefined-variables')


def require(condition, message):
    if not condition:
        raise AssertionError('check-gate test: ' + message)


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def run(args, variables=None, **options):
    return subprocess.run(args, env={**BASE, **(variables or {})}, timeout=20,
                          stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, **options)


def make4():
    result = run([MAKE, '--version'])
    version = re.match(rb'GNU Make ([0-9]+)(?:\.|\s|$)', result.stdout)
    return result.returncode == 0 and version is not None and int(version[1]) >= 4


def environment_reads():
    tree = ast.parse(GATE.read_bytes(), filename=str(GATE))
    parents = {child: node for node in ast.walk(tree) for child in ast.iter_child_nodes(node)}
    allowed = {'MAKEFLAGS', 'GNUMAKEFLAGS', 'CHECK_INFRA_SERIAL', 'TMPDIR', 'LC_ALL'}
    symbols = {'os': 'os'}
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            symbols.update((a.asname or a.name, 'os') for a in node.names if a.name == 'os')
        elif isinstance(node, ast.ImportFrom) and node.module == 'os':
            symbols.update((a.asname or a.name, 'os.' + a.name) for a in node.names)

    def symbol(node):
        if isinstance(node, ast.Name):
            return symbols.get(node.id, node.id)
        if isinstance(node, ast.Attribute):
            return symbol(node.value) + '.' + node.attr
        return ''

    def handoff(node):
        return isinstance(node, ast.Assign) and len(node.targets) == 1 and symbol(node.targets[0]) == 'MAKE_ENV'

    def make_environment(node):
        call = parents[node]
        return isinstance(call, ast.Call) and symbol(call.func) == 'os.posix_spawnp' and call.args[2:3] == [node]

    for node in ast.walk(tree):
        parent = parents.get(node)
        if isinstance(node, ast.Constant) and node.value == '/proc/self/environ':
            # Its file handle is scoped to the single assignment rebuilding make's original environment.
            item = parents.get(parent)
            block = parents.get(item)
            require(isinstance(parent, ast.Call) and symbol(parent.func) == 'open'
                    and isinstance(item, ast.withitem) and isinstance(block, ast.With)
                    and len(block.body) == 1 and handoff(block.body[0]), 'unexpected /proc environment read')
            continue
        name = symbol(node)
        if name == 'MAKE_ENV' and isinstance(node.ctx, ast.Load):
            # The complete environment (including the pre-locale /proc snapshot) goes only to make.
            require(make_environment(node), 'MAKE_ENV used outside the make environment handoff')
            continue
        if name == 'os.environ':
            whole = node
            if symbol(parent) == 'os.environ.copy' and isinstance(parents[parent], ast.Call):
                whole = parents[parent]
            elif isinstance(parent, ast.Call) and symbol(parent.func) == 'dict' and parent.args == [node]:
                whole = parent
            destination = parents[whole]
            if make_environment(whole) or (handoff(destination) and destination.value is whole):
                continue
            if isinstance(parent, ast.Subscript) and parent.value is node:
                key = parent.slice
            elif (isinstance(parent, ast.Compare) and parent.comparators == [node]
                  and isinstance(parent.ops[0], (ast.In, ast.NotIn))):
                key = parent.left
            elif symbol(parent) == 'os.environ.get':
                continue  # The getter is checked below.
            else:
                raise AssertionError('unexpected whole-environment read at line %d' % node.lineno)
        elif name in ('os.getenv', 'os.environ.get'):
            require(isinstance(parent, ast.Call) and parent.func is node, 'environment getter used without a key')
            key = parent.args[0] if parent.args else next((kw.value for kw in parent.keywords if kw.arg == 'key'), None)
        else:
            continue
        variable = key.value if isinstance(key, ast.Constant) else '<dynamic>'
        require(variable in allowed, 'unexpected environment read: %s' % variable)


def portable(group, real_make):
    if group == 'flags':
        environment_reads()
        mode = load('gate', GATE).mode
        # GNU make 4.3 captures. These inputs still exercise the reader on older makes.
        rows = [('-j', ' -j', 'serial'), ('-j1', ' -j1', 'serial'),
                ('-j2', ' -j2 --jobserver-auth=3,4', 'serial'),
                ('-kj2', 'k -j2 --jobserver-auth=3,4', 'serial'), ('-l2', ' -l2', 'serial'),
                ('--jobs=2', ' -j2 --jobserver-auth=3,4', 'serial'),
                ('-n', 'n', 'refuse'), ('-q', 'q', 'refuse'), ('-t', 't', 'refuse'),
                ('-s', 's', 'overlap'), ('-k', 'k', 'overlap'), ('-w', 'w', 'overlap')]
        Path('Makefile').write_text(".PHONY: flags\nflags:\n\t+@printf '%s' '$(MAKEFLAGS)' > flags.out\n")
        for option, captured, expected in rows:
            require(mode(captured) == expected, 'wrong mode for captured flags ' + option)
            if real_make:
                result = run([MAKE, option, 'flags'])
                require(result.returncode == 0 and Path('flags.out').is_file(),
                        'make did not record flags for ' + option)
                flags = Path('flags.out').read_text()
                Path('flags.out').unlink()
                require(mode(flags) == expected, 'wrong mode for real make ' + option)
        for flags in ['j1', 'j2', 'kl2']:
            require(mode(flags) == 'serial', 'undashed scheduling flag ignored')
        for flags in [' -- VAR=-j2', ' -- VAR=n', ' -- VAR=-n OTHER=-l2', " -- -j2=value"]:
            require(mode(flags) == 'overlap', 'assignment changed the execution mode')
        for options, expected in ((NO_EXEC, "refuse"), (JOB_LIMIT, "serial"), (HARMLESS, "overlap")):
            for option in options:
                require(mode(option) == expected, f"{option} did not select {expected}")
        return

    Path('Makefile').write_text('a b:\n\t@echo ran > ran\n')
    for args in [[], [MAKE], [MAKE, 'a'], [MAKE, 'a', 'b', 'b'], [MAKE, 'a=b', 'b'],
                 [MAKE, 'a', '-k'], [MAKE, '', 'b'], [MAKE, 'a', 'b/c']]:
        result = run(CLI[:3] + args)
        require((result.returncode, result.stdout, result.stderr, Path('ran').exists()) ==
                (125, b'', b'check-gate: usage: MAKE FIRST SECOND\n', False), 'usage ran work or gave wrong reply')
    # Record either invocation even when a real make would suppress its recipes.
    adapter = Path("record-make")
    adapter.write_text('#!/bin/sh\nprintf "%s\\n" "$1" >> ran\n')
    adapter.chmod(0o755)
    rows = [{"MAKEFLAGS": flag} for flag in ("n", "q", "t", "ksn -- VAR=x", "-q", *NO_EXEC)]
    rows += [{"GNUMAKEFLAGS": flag} for flag in ("-n", "-t", "-q", "--rec")]
    rows += [{"MAKEFLAGS": "-j2", "GNUMAKEFLAGS": "-q"},
             {"MAKEFLAGS": "-n", "GNUMAKEFLAGS": "-j2"}]
    for variables in rows:
        result = run([*CLI[:3], str(adapter.resolve()), "a", "b"], variables)
        require((result.returncode, result.stdout, result.stderr, Path("ran").exists()) ==
                (125, b"", b"check-gate: make execution disabled\n", False),
                f"{variables} ran a make or missed the refusal")


# In the copy cases the later make's recipe actually observes the earlier make exit
# before it emits any bytes. File polling is only a barrier, with a deadlock timeout.
SIDE = r'''import fcntl, os, sys, time
from pathlib import Path
def await_(ready):
    deadline = time.monotonic() + 12
    while not ready():
        if time.monotonic() > deadline: sys.exit(97)
        time.sleep(.002)
me, action = sys.argv[1:]
other = 'b' if me == 'a' else 'a'
if action in ("serial", "overlap"):
    def count(delta):
        with open("count", "r+") as counter:
            fcntl.flock(counter, fcntl.LOCK_EX)
            current, peak = map(int, counter.read().split())
            current += delta
            counter.seek(0)
            counter.write(f"{current} {max(peak, current)}")
            counter.truncate()
    def event(sign):
        with open("events", "a") as events:
            events.write(me + sign)
    count(1)
    event("+")
    Path(me + ".started").touch()
    await_(Path(me + ".release").exists)
    Path(me + ".finished").touch()
    await_(Path(me + ".leave").exists)
    event("-")
    count(-1)
else:
    first, ending = action.split('-')
    if me == first:
        Path('make.pid.tmp').write_text(str(os.getppid()))
        Path('make.pid.tmp').rename('make.pid')
        await_(Path('observed').exists)
    else:
        await_(Path('make.pid').exists)
        pid = int(Path('make.pid').read_text())
        def make_state():
            try: return Path(f'/proc/{pid}/stat').read_text().rpartition(')')[2].split()
            except (FileNotFoundError, ProcessLookupError): return []
        birth = make_state()[19]
        Path('observed').touch()
        def exited():
            state = make_state()
            return not state or state[0] == 'Z' or state[19] != birth
        await_(exited)
    if me == 'a':
        os.write(1, b'live\0\xff'); os.write(2, b'live-error')
    elif ending != 'empty':
        data = bytes(range(256))*8192
        os.write(1, data); os.write(2, data[::-1])
        if ending == 'lf': os.write(2, b'\n')
'''


def make_sides(action):
    Path('side.py').write_text(SIDE)
    Path('Makefile').write_text('.PHONY: a b\na b:\n\t@python3 -B side.py $@ ' + action + '\n')



def scheduled(args, variables, overlap, label):
    for me in ("a", "b"):
        for suffix in ("started", "release", "finished", "leave"):
            Path(f"{me}.{suffix}").unlink(missing_ok=True)
    Path("count").write_text("0 0")
    Path("events").write_text("")
    with subprocess.Popen(args, env={**BASE, **variables}, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE) as child:
        deadline = time.monotonic() + 15
        try:
            def barrier(sides, arrived, release):
                for me in sides:
                    while not Path(f"{me}.{arrived}").exists():
                        require(child.poll() is None and time.monotonic() < deadline,
                                f"{label} did not cross {me}.{arrived}")
                        time.sleep(0.003)
                for me in sides:
                    Path(f"{me}.{release}").touch()
            for sides in (("ab",) if overlap else ("a", "b")):
                barrier(sides, "started", "release")
                barrier(sides, "finished", "leave")
            out, err = child.communicate(timeout=12)
        finally:
            if child.poll() is None:
                child.terminate()
    require(b"jobserver unavailable" not in err, "jobserver descriptors were lost")
    require(child.returncode == 0 and
            ((re.fullmatch(SUMMARY, out) and not err) if overlap else (not out and err == SERIAL)),
            f"{label} scheduling diagnostic or exit status differs")
    peak = "0 2" if overlap else "0 1"
    require(Path("count").read_text() == peak, f"{label} recipe lifetime counter differs")
    if not overlap:
        require(Path("events").read_text() == "a+a-b+b-",
                f"{label} serial side lifetimes overlapped or ran out of order")


def scheduling(real_make):
    for variables in ({}, {"MAKEFLAGS": " -- VAR=-j2"}, {"MAKEFLAGS": " -- VAR=n"}):
        make_sides("overlap")
        scheduled(CLI + ["a", "b"], variables, True, str(variables))
    for options, variables in ((["-j2"], {}), (["-j1"], {}), ([], {"MAKEFLAGS": "-j2"}),
                               ([], {"CHECK_INFRA_SERIAL": "1"})):
        if options and not real_make:
            continue
        make_sides("serial")
        with Path("Makefile").open("a") as mk:
            mk.write('outer:\n\t+@$(MAKE) --no-print-directory inner\n'
                     'inner:\n\t+@exec "$(PYTHON)" -B "$(GATE)" "$(MAKE)" a b\n')
        args = [MAKE, "--no-print-directory", *options, "outer"] if options else CLI + ["a", "b"]
        scheduled(args, {**variables, "GATE": str(GATE), "PYTHON": sys.executable},
                  False, str(options or variables))
    # A stand-in keeps diagnostics from GNU make's own parsing (including a
    # synthetic jobserver descriptor) out of the direct gate contract.
    adapter = Path("side-make")
    adapter.write_text('#!/bin/sh\nexec python3 -B side.py "$1" "$ACTION"\n')
    adapter.chmod(0o755)
    for name, flags, overlap in ([("MAKEFLAGS", flag, False) for flag in JOB_LIMIT]
                                 + [("GNUMAKEFLAGS", "-j2", False)]
                                 + [("MAKEFLAGS", flag, True) for flag in HARMLESS]):
        action = "overlap" if overlap else "serial"
        scheduled([*CLI[:3], str(adapter.resolve()), "a", "b"],
                  {name: flags, "ACTION": action}, overlap, f"{name}={flags}")

    serial = {"CHECK_INFRA_SERIAL": "1"}
    Path("Makefile").write_text("a:\n\t@exit 1\nb:\n\t@echo ran > ran\n")
    result = run(CLI + ["a", "b"], serial)
    require(result.returncode == 2 and not Path("ran").exists(), "serial first failure ran second")
    Path("Makefile").write_text("a:\n\t@echo ran > first\nb:\n\t@exit 1\n")
    result = run(CLI + ["a", "b"], serial)
    require(Path("first").exists() and result.returncode == 2, "serial second make lost exit 2")
    adapter.write_text('#!/bin/sh\n[ "$1" = a ] && exit 0\nkill -TERM "$$"\n')
    result = run([*CLI[:3], str(adapter.resolve()), "a", "b"], serial)
    require(result.returncode == 128 + signal.SIGTERM, "serial second make lost its signal")


def slow_pipe():
    rd, wr = os.pipe()
    os.set_blocking(wr, False)
    data = bytearray()
    try:
        with tempfile.TemporaryFile() as err, subprocess.Popen(
                CLI + ['a', 'b'], stdin=subprocess.DEVNULL, stdout=wr, stderr=err, env=BASE) as child:
            try:
                deadline = time.monotonic() + 20
                while True:
                    require(time.monotonic() < deadline, 'nonblocking replay stuck')
                    if select.select([rd], [], [], .01)[0]:
                        data.extend(os.read(rd, 8192))
                        time.sleep(.001)  # Pace the reader; the byte comparison determines success.
                    elif child.poll() is not None:
                        # The writer has exited. Recheck for a final write racing poll().
                        if not select.select([rd], [], [], 0)[0]:
                            break
                require(not os.get_blocking(wr), 'replay changed the output descriptor flags')
                err.seek(0)
                return subprocess.CompletedProcess(child.args, child.returncode, data, err.read())
            finally:
                if child.poll() is None:
                    child.kill()
                child.wait()
    finally:
        os.close(rd)
        os.close(wr)


def copy_cases():
    live = b'live\0\xff'
    data = bytes(range(256)) * 8192
    for first in ['a', 'b']:
        for ending in ['lf', 'unterminated', 'empty', 'slow']:
            for marker in ['make.pid', 'observed']:
                Path(marker).unlink(missing_ok=True)
            make_sides(first + '-' + ending)
            result = slow_pipe() if ending == 'slow' else run(CLI + ['a', 'b'])
            require(result.returncode == 0, 'binary replay returned an error')
            require(result.stderr == b'live-error', 'first side stderr was redirected or modified')
            expected = live if ending == 'empty' else live + data + data[::-1] + b'\n'
            require(result.stdout[:len(expected)] == expected, 'binary replay bytes or framing differ')
            require(re.fullmatch(SUMMARY, result.stdout[len(expected):]), 'binary replay boundary or duration differs')


def faults():
    Path("Makefile").write_text("a:\n\t@echo ran > ran\nb:\n\t@echo ran > ran-b\n\t@printf 'payload'\n")
    result = run(CLI + ['a', 'b'], {'TMPDIR': str(Path('Makefile').resolve())})
    require(result.returncode == 125 and FAULT in result.stderr.splitlines(keepends=True)
            and not Path('ran').exists(), 'unusable spool directory admitted work')
    with open('/dev/full', 'wb', buffering=0) as sink:
        result = subprocess.run(CLI + ['a', 'b'], env=BASE, stdin=subprocess.DEVNULL, stdout=sink,
                                stderr=subprocess.PIPE, timeout=20)
    require(result.returncode == 125 and FAULT in result.stderr.splitlines(keepends=True),
            'full output sink returned wrong status or diagnostic')

    with open('/dev/full', 'wb', buffering=0) as sink:
        for args, flags, expected in [(CLI[:3], '', b'check-gate: usage: MAKE FIRST SECOND\n'),
                                      (CLI + ['a', 'b'], 'n', b'check-gate: make execution disabled\n')]:
            result = subprocess.run(args, env={**BASE, 'MAKEFLAGS': flags}, stdin=subprocess.DEVNULL,
                                    stderr=sink, stdout=subprocess.PIPE, timeout=20)
            require(result.returncode == 125 and result.stdout == expected,
                    'unwritable stderr hid refusal or changed status')

    for marker in ("ran", "ran-b"):
        Path(marker).unlink(missing_ok=True)
    closed = run(CLI + ['a', 'b'], preexec_fn=lambda: os.close(1))
    require(closed.returncode == 125 and FAULT in closed.stderr.splitlines(keepends=True),
            'closed output was reused by the runner')
    require(not any(Path(marker).exists() for marker in ("ran", "ran-b")),
            "closed output admitted a make before failing")
    serial = run(CLI + ['a', 'b'], {'CHECK_INFRA_SERIAL': '1'}, preexec_fn=lambda: os.close(2))
    require(serial.returncode == 0 and serial.stdout == SERIAL + b'payload',
            'serial execution lost its diagnostic with closed stderr')
    silent = run(CLI + ['a', 'b'], preexec_fn=lambda: os.close(2))
    require(silent.returncode == 0 and re.fullmatch(b'payload\n' + SUMMARY, silent.stdout),
            'closed error descriptor affected replay')


def full_tmpfs():
    """Called only inside an isolated, private mount namespace."""
    import errno
    mount = run(['mount', '-t', 'tmpfs', '-o', 'size=64k,nr_inodes=4', 'tmpfs', 'tiny'])
    if mount.returncode:
        return 77
    full = Path('tiny/full')
    full.write_bytes(bytes(65536))
    result = run(CLI + ['a', 'b'], {'TMPDIR': str(full.parent.resolve())})
    require(result.returncode == 125 and result.stderr == FAULT and not Path('ran').exists(),
            'full tmpfs data blocks admitted work')
    full.unlink()
    for number in range(10):
        try:
            (Path('tiny') / str(number)).touch()
        except OSError as exc:
            require(exc.errno == errno.ENOSPC, 'small tmpfs failed before it filled')
            break
    else:
        require(False, 'small tmpfs did not exhaust its inodes')
    result = run(CLI + ['a', 'b'], {'TMPDIR': str(Path('tiny').resolve())})
    require(result.returncode == 125 and result.stderr == FAULT and not Path('ran').exists(),
            'exhausted tmpfs admitted work')
    return 0


SNAP_SHELL = """#!/bin/sh
while IFS=: read -r name bits; do
    case "$name" in SigIgn|SigBlk|SigCgt) printf '%s:%s\\n' "$name" "$bits";; esac
done </proc/self/status > "$1.sig"
exec python3 -B snapshot.py "$1"
"""
SNAP = """import fcntl, hashlib, json, os, sys
fds = {}
for entry in os.listdir('/proc/self/fd'):
    fd = int(entry)
    try: target = os.readlink('/proc/self/fd/' + entry)
    except FileNotFoundError: continue
    fds[entry] = target
    if fd > 2:
        try: os.write(fd, b'Z')
        except OSError: pass
# Python can change LC_CTYPE at startup; compare the recipe's actual exec environment.
with open('/proc/self/environ', 'rb') as f: entries = sorted(filter(None, f.read().split(b'\\0')))
data = b'\\0'.join(entries)
record = dict(names=[os.fsdecode(entry.partition(b'=')[0]) for entry in entries],
    digest=hashlib.sha256(data).hexdigest(),
    sid=os.getsid(0), fds=fds, append=all(fcntl.fcntl(i, fcntl.F_GETFL) & os.O_APPEND for i in [1, 2]),
    anonymous=os.fstat(1).st_nlink == 0)
with open(sys.argv[1]+'.json','w') as f: json.dump(record, f)
"""


def snapshot():
    Path('Makefile').write_text('.PHONY: a b\na b:\n\t@./snapshot.sh $@\n')
    Path('snapshot.sh').write_text(SNAP_SHELL)
    Path('snapshot.sh').chmod(0o700)
    Path('snapshot.py').write_text(SNAP)

    def capture(args, side, variables):
        with open('input', 'a+b') as inp, open('output', 'w+b') as out, open('errors', 'w+b') as err, \
                open('inherited', 'a+b') as inherited:
            result = subprocess.run(args, env={'PATH': BASE['PATH'], **variables}, stdin=inp, stdout=out,
                                    stderr=err, pass_fds=(inherited.fileno(),), timeout=20,
                                    preexec_fn=lambda: signal.pthread_sigmask(
                                        signal.SIG_BLOCK, [signal.SIGTERM, signal.SIGUSR1]))
            require(result.returncode == 0, 'writing inherited descriptors changed status')
        return read(side)

    def read(side):
        result = json.loads(Path(side + '.json').read_text())
        result['signals'] = Path(side + '.sig').read_text().splitlines()
        require(len(result['signals']) == 3, 'recipe signal snapshot incomplete')
        return result

    for variables, overlap in [({'CHECK_INFRA_SERIAL': '1'}, False), ({}, True), ({'LC_CTYPE': 'C'}, True)]:
        plain = [capture([MAKE, s], s, variables) for s in ['a', 'b']]
        observed = [capture(CLI + ['a', 'b'], 'a', variables), read('b')]
        for i, (ref, actual) in enumerate(zip(plain, observed)):
            require(actual['signals'] == ref['signals'], 'recipe signal state differs from plain make')
            require(actual['names'] == ref['names'] and actual['digest'] == ref['digest'],
                    'recipe environment differs from plain make')
            require(actual['sid'] == ref['sid'], 'recipe moved to another session')
            descriptors = actual['fds'].copy()
            if overlap and i == 1:
                require(descriptors['0'] == '/dev/null' and descriptors['1'] == descriptors['2']
                        and actual['anonymous'] and actual['append'], 'second side spool descriptors differ')
                descriptors.update({n: ref['fds'][n] for n in ['0', '1', '2']})
            require(descriptors == ref['fds'], 'private or missing recipe descriptor')

    # GNU make can set O_APPEND itself. Observe both outputs at its exec boundary.
    Path('Makefile').write_text('a b:\n\t@:\n')
    adapter = Path('inspect-make')
    adapter.write_text(f'#!{sys.executable}\nimport fcntl, os, sys\n'
                       "if sys.argv[1] == 'b':\n"
                       "    with open('append', 'w') as f:\n"
                       "        f.write(str(all(fcntl.fcntl(i, fcntl.F_GETFL) & os.O_APPEND for i in (1, 2))))\n"
                       f'os.execv({MAKE!r}, [{MAKE!r}, *sys.argv[1:]])\n')
    adapter.chmod(0o700)
    result = run(CLI[:3] + ['./inspect-make', 'a', 'b'])
    require(result.returncode == 0 and Path('append').read_text() == 'True',
            'spool was not opened for append at make entry')


def tmpfs_case():
    if not all(shutil.which(command, path=BASE['PATH']) for command in ('unshare', 'mount')):
        return False
    Path('tiny').mkdir()
    prefix = ['unshare', '--user', '--map-root-user', '--mount', '--propagation', 'private']
    if run(prefix + ['true']).returncode != 0:
        return False
    result = run(prefix + [sys.executable, '-B', str(HERE / 'check-gate-test.py'), '--tmpfs'])
    require(result.returncode in [0, 77], 'exhausted tmpfs test failed')
    return result.returncode == 0


def closing_line(linux, real_make, ran_tmpfs):
    missing = []
    if not linux:
        missing.append('process tests')
    if not real_make:
        missing.append('real make rows')
    if not ran_tmpfs:
        missing.append('tmpfs case')
    complete = 'check-gate test: complete'
    return complete + (' (not run here: ' + ', '.join(missing) + ')' if missing else '')


def closing_cases():
    for linux, real_make, ran_tmpfs, expected in [
            (True, True, True, 'check-gate test: complete'),
            (True, True, False, 'check-gate test: complete (not run here: tmpfs case)'),
            (True, False, True, 'check-gate test: complete (not run here: real make rows)'),
            (True, False, False, 'check-gate test: complete (not run here: real make rows, tmpfs case)'),
            (False, True, True, 'check-gate test: complete (not run here: process tests)'),
            (False, True, False, 'check-gate test: complete (not run here: process tests, tmpfs case)'),
            (False, False, True, 'check-gate test: complete (not run here: process tests, real make rows)'),
            (False, False, False,
             'check-gate test: complete (not run here: process tests, real make rows, tmpfs case)')]:
        require(closing_line(linux, real_make, ran_tmpfs) == expected, 'wrong completion line')



CONTROLS = (signal.SIGHUP, signal.SIGINT, signal.SIGTERM)


def wait_fixture(pid, mask, terminate=False, group_fd=None):
    # A handler only remembers the signal. The wait and forward below always
    # address our still-unreaped child, even during a signal/exit race.
    caught = []
    for sig in CONTROLS:
        signal.signal(sig, lambda num, frame: caught.append(num))
    signal.pthread_sigmask(signal.SIG_SETMASK, mask)
    sent = False
    if group_fd is not None:
        # The fresh group leader owns the pipe until it exits. Observe EOF
        # without reaping it, keeping the group ID reserved through SIGKILL.
        while not caught and not select.select([group_fd], [], [], 0.05)[0]:
            pass
        # The unreaped group leader pins the group ID even if it has just
        # exited. EOF means the worker closed its non-inheritable descriptor.
        # Darwin answers EPERM, not ESRCH, for a group that still exists but
        # whose members have all exited: nothing in it is alive.
        try:
            os.killpg(pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass
        _, status = os.waitpid(pid, 0)
        while True:
            try:
                os.killpg(pid, 0)
            except (ProcessLookupError, PermissionError):
                break
            time.sleep(0.005)
    else:
        while True:
            done, status = os.waitpid(pid, os.WNOHANG)
            if done:
                break
            if caught and not sent:
                os.kill(pid, signal.SIGKILL if terminate else caught[0])
                sent = True
            time.sleep(0.005)
    code = os.waitstatus_to_exitcode(status)
    return 128 + caught[0] if caught else (128 - code if code < 0 else code)


def fixture_worker(groups, mask, runner):
    # This subreaper starts without children. Everything it adopts belongs to
    # this fixture, including grandchildren that formed their own sessions.
    linux = sys.platform.startswith("linux")
    harness = load("entry_supervisor", HERE / "check-gate-process.py") if linux else None
    if harness:
        harness.supervise()
    else:
        # Only descendants of this fixture supervisor can join its new session.
        os.setsid()
    with tempfile.TemporaryDirectory() as directory:
        reader, writer = (None, None) if linux else os.pipe()
        pid = os.fork()
        if not pid:
            if reader is not None:
                os.close(reader)
                os.setpgid(0, 0)
            for sig in CONTROLS:
                signal.signal(sig, signal.SIG_DFL)
            signal.pthread_sigmask(signal.SIG_SETMASK, mask)
            tempfile.tempdir = directory
            os.environ["TMPDIR"] = directory
            # Exit through the normal top-level exception handlers. Never
            # unwind the supervisor's TemporaryDirectory in this child.
            try:
                status = runner(groups)
            finally:
                sys.stdout.flush()
                sys.stderr.flush()
            os._exit(status)
        if reader is not None:
            os.close(writer)
            os.setpgid(pid, pid)
        try:
            return wait_fixture(pid, mask, terminate=True, group_fd=reader)
        finally:
            if reader is not None:
                os.close(reader)
            if harness:
                harness.cleanup()


def isolated(groups, runner):
    mask = signal.pthread_sigmask(signal.SIG_BLOCK, CONTROLS)
    signal.signal(signal.SIGCHLD, signal.SIG_DFL)
    child = os.fork()
    if child == 0:
        os._exit(fixture_worker(groups, mask, runner))
    return wait_fixture(child, mask)


def entry_cases(harness):
    # The outer test is itself a subreaper. At entry return a leaked fixture
    # process, alive or a zombie, would immediately appear among its children.
    entry = str(HERE.parent / "test-check-gate.sh")
    bash = shutil.which("bash")
    for phase, sig in [("closing", None), ("direct", None)] + [
            (phase, sig) for phase in ("serial", "process", "portable") for sig in CONTROLS]:
        with tempfile.TemporaryDirectory() as home:
            root = Path(home)
            tmp = root / "tmp"
            tmp.mkdir()
            variables = {**BASE, "TMPDIR": str(tmp)}
            reader, writer = os.pipe()
            if sig is None:
                # Observe even a suppressed signal request for the sentinel.
                # sitecustomize runs before the exec'd Python entry imports os.
                (root / "sitecustomize.py").write_text(
                    "import os\nfrom pathlib import Path\n"
                    f"target = int(Path({str(root / 'sentinel')!r}).read_text())\n"
                    "original = os.kill\ndef observe(pid, sig):\n"
                    f"    if pid == target: Path({str(root / 'signalled')!r}).touch()\n"
                    "    return original(pid, sig)\nos.kill = observe\n"
                    f"Path({str(root / 'armed')!r}).touch()\n")
                variables["PYTHONPATH"] = str(root)
                variables["PYTHONDONTWRITEBYTECODE"] = "1"
            if phase == "portable":
                # Force the portable path in a real entry. Hold its first flags
                # command (after the version probe) until the entry is signalled.
                (root / "sitecustomize.py").write_text("import sys\nsys.platform = 'darwin'\n")
                standin = root / "make"
                standin.write_text(f"#!{sys.executable}\nimport os, signal, sys, time\nfrom pathlib import Path\n"
                                   "if sys.argv[1:] == ['--version']: print('GNU Make 4.0')\n"
                                   "elif sys.argv[1:] == ['-j', 'flags']:\n"
                                   "    parent = os.getpid()\n"
                                   "    if os.fork(): os._exit(0)\n"
                                   "    while os.getppid() == parent: time.sleep(0.002)\n"
                                   "    signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
                                   f"    Path({str(root / 'portable.pid')!r}).write_text(str(os.getpid()))\n"
                                   f"    Path({str(root / 'portable.ready')!r}).touch()\n"
                                   "    signal.pause()\n")
                standin.chmod(0o755)
                variables.update(PATH=str(root) + os.pathsep + BASE["PATH"], PYTHONPATH=str(root),
                                 PYTHONDONTWRITEBYTECODE="1")
            pid = os.fork()
            if not pid:
                os.close(writer)
                if sig is None:
                    sentinel = os.fork()
                    if sentinel == 0:
                        os.read(reader, 1)
                        os._exit(0)
                    (root / "sentinel").write_text(str(sentinel))
                os.close(reader)
                if phase == "direct":
                    os.execve(sys.executable, [sys.executable, "-B", str(HERE / "check-gate-process.py"),
                                               "protocol"], variables)
                os.execve(bash, [bash, entry, "flags" if phase == "portable" else phase], variables)
            os.close(reader)
            try:
                if sig is not None:
                    marker = "a.started" if phase == "serial" else "*.ready"
                    harness.until(lambda: (root / "portable.ready").exists() if phase == "portable"
                                  else any(tmp.rglob(marker)),
                                  f"entry did not reach the {phase} recipe barrier")
                    os.kill(pid, sig)
                result = []
                adopted = {}
                def completed():
                    if phase == "portable":
                        # This outer Linux subreaper takes the place of init on
                        # the simulated host. Reap exited orphans as init would.
                        harness.reap(adopted)
                        if pid in adopted:
                            result.append(adopted[pid])
                        return pid in adopted
                    done, status = os.waitpid(pid, os.WNOHANG)
                    if done:
                        result.append(os.waitstatus_to_exitcode(status))
                    return bool(done)
                harness.until(completed, f"entry did not finish {phase}")
                require(result == [128 + sig if sig else 0], f"entry lost {phase} status {sig}")
                require(not any(tmp.iterdir()), f"entry left {phase} files after {sig}")
                if sig is None:
                    sentinel = int((root / "sentinel").read_text())
                    require((root / "armed").is_file(), "entry signal trap did not arm")
                    require(not (root / "signalled").exists(), "entry requested a signal for caller child")
                    require(harness.children() == [sentinel] and
                            os.waitpid(sentinel, os.WNOHANG) == (0, 0), "entry lost caller child")
                    os.close(writer)
                    writer = None
                    os.waitpid(sentinel, 0)
                else:
                    if phase == "portable":
                        held = int((root / "portable.pid").read_text())
                        require(adopted.get(held) == -signal.SIGKILL,
                                "portable entry left the held recipe alive")
                    require(not harness.children(), f"entry left {phase} processes after {sig}")
            finally:
                if writer is not None:
                    os.close(writer)
                harness.cleanup()


def main(groups):
    entry = groups[:1] == ["--entry"]
    if entry:
        groups = groups[1:]
    linux = sys.platform.startswith('linux')
    real_make = make4()
    ran_tmpfs = False
    harness = load('gate_process_tests', HERE / 'check-gate-process.py') if linux else None
    if harness:
        harness.supervise()
    with contextlib.ExitStack() as stack:
        saved = Path.cwd()
        scratch = Path(stack.enter_context(tempfile.TemporaryDirectory()))
        stack.callback(os.chdir, saved)
        if harness:
            stack.callback(harness.cleanup)
        tests = ['closing', 'flags', 'usage'] + (['serial', 'copy', 'snapshot', 'faults'] if linux else [])
        if linux and (entry or groups):
            tests += ["ownership", "process"]
        for group in groups or tests:
            require(group in tests, 'unknown test group')
            work = scratch / group
            work.mkdir()
            os.chdir(work)
            if group == 'closing':
                closing_cases()
            elif group in ['flags', 'usage']:
                portable(group, real_make)
            elif group == 'serial':
                scheduling(real_make)
            elif group == 'copy':
                copy_cases()
            elif group == 'snapshot':
                snapshot()
            elif group == "ownership":
                entry_cases(harness)
            elif group == "process":
                status = subprocess.run([sys.executable, "-B", str(HERE / "check-gate-process.py")]).returncode
                require(status == 0, "process rows failed")
            else:
                faults()
                Path('ran').unlink(missing_ok=True)
                ran_tmpfs = tmpfs_case()
    if entry and not groups:
        print(closing_line(linux, real_make, ran_tmpfs))


def run_tests(groups):
    try:
        main(groups)
        return 0
    except SystemExit as exc:
        return exc.code
    except AssertionError as exc:
        print(str(exc), file=sys.stderr)
    except (OSError, subprocess.SubprocessError, ValueError):
        print("check-gate test: fixture setup or execution failed", file=sys.stderr)
    return 1


if __name__ == "__main__":
    if sys.argv[1:] == ["--tmpfs"]:
        sys.exit(full_tmpfs())
    sys.exit(isolated(sys.argv[1:], run_tests))
