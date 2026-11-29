"""Linux lifetime tests. All signalled processes descend from this dedicated reaper."""
from collections import namedtuple
import ctypes
import errno
import importlib.util
import io
import os
from pathlib import Path
import re
import runpy
import shlex
import signal
import sys
import tempfile
import time

HERE = Path(__file__).resolve()
GATE = HERE.parents[1] / "check-gate.py"
SIDES = ("first", "second")
CONTROL = (signal.SIGHUP, signal.SIGINT, signal.SIGTERM, signal.SIGQUIT)
STALE = "loss victim identity changed before KILL"
Proc = namedtuple("Proc", "pid parent start state")


class Failure(Exception):
    pass


def require(condition, message):
    if not condition:
        raise Failure("check-gate test: " + message)


def until(predicate, message):
    deadline = time.monotonic() + 12
    while not predicate():
        require(time.monotonic() < deadline, message)
        time.sleep(.002)  # Poll an explicit event; elapsed time only detects a hang.


def supervise():
    signal.signal(signal.SIGCHLD, signal.SIG_DFL)
    prctl = ctypes.CDLL(None).prctl
    prctl.argtypes = [ctypes.c_int] + [ctypes.c_ulong] * 4
    prctl.restype = ctypes.c_int
    require(prctl(36, 1, 0, 0, 0) == 0, "fixture subreaper unavailable")


def children():
    pid = os.getpid()
    return [int(p) for p in Path(f"/proc/self/task/{pid}/children").read_text().split()]


def reap(statuses):
    while True:
        try:
            pid, status = os.waitpid(-1, os.WNOHANG)
        except ChildProcessError:
            return True
        if not pid:
            return False
        statuses[pid] = os.waitstatus_to_exitcode(status)


def cleanup():
    # Only our direct children. An exited child remains ours until the next wait.
    while not reap({}):
        for pid in children():
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        time.sleep(.002)


def put(name, value=""):
    pending = Path(name + ".new")
    pending.write_text(str(value))
    pending.rename(name)


def mark(name):
    until(Path(name).exists, "fixture did not reach its barrier")


def gone(pid):
    return not Path(f"/proc/{pid}").exists()


def pid_in(name):
    mark(name)
    return int(Path(name).read_text())


def fixture(mode, side):
    """A scratch make recipe. Its parent is the real side make."""
    if mode == "chain":
        chain_fixture(side)
        return
    if mode == "write-only":
        import fcntl
        for fd in (1, 2):
            flags = fcntl.fcntl(fd, fcntl.F_GETFL)
            require(flags & os.O_APPEND and flags & os.O_ACCMODE == os.O_WRONLY,
                    "readable or non-append spool descriptor")
            os.write(fd, b"x")
            try:
                os.pread(fd, 1, 0)
            except OSError as exc:
                require(exc.errno == errno.EBADF, "unexpected spool read error")
            else:
                require(False, "read back second-side spool")
        os.write(1, b"\nspool descriptors verified\n")
        return
    if mode == "make-state":
        parent = Path("/proc") / str(os.getppid())
        def waiting_make():
            rows = dict(line.split(":", 1) for line in (parent / "status").read_text().splitlines()
                        if ":" in line)
            if rows["State"].strip().startswith("S"):
                put(side + ".state", "\n".join((rows["Name"].strip(), rows["SigBlk"].strip(),
                                               rows["SigIgn"].strip(), str(os.getpgrp()))))
                return True
            return False

        until(waiting_make, "recipe parent never waited for its child")
        return
    if mode == "barrier":
        if side == "second" and Path("caller.pid").exists() and not Path("first.done").exists():
            put("caller-overlap")
        put(side + ".ready", os.getpid())
        mark(side + ".release")
        put(side + ".done")
        return
    if mode == "hold":
        put(side + ".ready", os.getpid())
        signal.pause()
        return
    if mode == "stop":
        for kind in ("writer", "ignorer"):
            if os.fork() != 0:
                continue
            os.setsid()
            if kind == "writer":
                def finish(_signum, _frame):
                    signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM})
                    put("terminating")
                    mark("finish-write")
                    os.write(1, b"graceful last write\n")
                    os._exit(0)
                signal.signal(signal.SIGTERM, finish)
                os.write(2, b"partial spool\x00\xff\n")
            else:
                signal.signal(signal.SIGTERM, signal.SIG_IGN)
            put(kind + ".pid", os.getpid())
            while True:
                signal.pause()
        mark("writer.pid")
        mark("ignorer.pid")
        put(side + ".ready", os.getpid())
        signal.pause()
        return
    put("leader.pid", os.getppid())
    child = os.fork()
    if child == 0:
        if mode in ("session", "closed"):
            os.setsid()
        if mode == "closed":
            os.closerange(0, 3)
        put("helper.pid", os.getpid())
        if mode in ("short", "same", "session", "closed"):
            mark("finish-child")
            if mode == "short":
                os.write(1, b"last child byte\xff")
        os._exit(71)
    mark("helper.pid")
    if mode == "joined":
        os.waitpid(child, 0)


def makefile(first, second):
    recipes = [f"{side}:\n\t@{recipe}\n" for side, recipe in zip(SIDES, (first, second))]
    Path("Makefile").write_text(".PHONY: first second\n" + "".join(recipes))


def recipe(mode, side):
    return "exec " + shlex.join((sys.executable, "-B", str(HERE), "fixture", mode, side))


def configure_gate(phase):
    # Pause the coordinator at fork boundaries, without interposing on side execs.
    coordinator = os.getpid()
    original = os.fork
    count = 0

    def fork():
        nonlocal count
        if os.getpid() == coordinator:
            count += 1
            target = {"before": 1, "between": 2, "new-guard": 2}.get(phase)
            if count == target:
                put("at-fork")
                mark("advance")
        pid = original()
        if pid == 0:
            put(f"guard-{count}.pid", os.getpid())
            if phase == "new-guard" and count == 1:
                put("at-guard")
                mark("advance")
        return pid

    os.fork = fork


def observe_settle(module):
    original = module.select.poll

    class Watch:
        def __init__(self):
            self.inner = original()

        def __getattr__(self, name):
            return getattr(self.inner, name)

        def poll(self, timeout=None):
            # Only the second guard owns helper.pid after reaping its make. A
            # positive wait here proves that the helper reached the settle window.
            if (timeout and timeout > 0 and not Path("settling").exists()
                    and Path("helper.pid").exists() and gone(pid_in("leader.pid"))
                    and pid_in("helper.pid") in children()):
                put("settling")
            return self.inner.poll(timeout)

    module.select.poll = Watch


def run_gate(program, phase="", settle=10, grace=.25, ignored=False, successor=False,
             ignore=(), serial=False, entry=None, prepare=None, prior_child=False, blocked=()):
    # Fork from a one-purpose fixture parent so the production entry sees a real parent.
    # No ambient make flags or credentials are needed for synthetic make recipes.
    settings = {"PATH": os.defpath, "LC_ALL": "C"}
    if serial:
        settings["CHECK_INFRA_SERIAL"] = "1"
    os.environ.clear()
    os.environ.update(settings)
    with open("log", "ab", buffering=0) as log:
        os.dup2(log.fileno(), 1)
        os.dup2(log.fileno(), 2)
    # With input closed, the log above can temporarily occupy fd 0.
    empty = os.open(os.devnull, os.O_RDONLY)
    if empty != 0:
        os.dup2(empty, 0)
        os.close(empty)
    os.set_inheritable(0, True)
    for sig in CONTROL:
        signal.signal(sig, signal.SIG_IGN if sig in ignore else signal.SIG_DFL)
    signal.pthread_sigmask(signal.SIG_BLOCK, blocked)
    if prior_child:
        if os.fork() == 0:
            put("caller.pid", os.getpid())
            mark("caller.release")
            os._exit(0)
        mark("caller.pid")
    if entry:
        # Plain make and the actual Python CLI start from the same dispositions.
        for sig in (signal.SIGPIPE, signal.SIGXFSZ):
            signal.signal(sig, signal.SIG_DFL)
        if entry == "plain":
            os.execlp(program, program, *SIDES)
        os.execl(sys.executable, sys.executable, "-B", str(GATE), program, *SIDES)
    if ignored:
        signal.signal(signal.SIGCHLD, signal.SIG_IGN)
    module = gate_module()
    module.SETTLE, module.GRACE = settle, grace
    if phase == "settle":
        observe_settle(module)
    elif phase == "serial-join":
        wait, spawn = os.waitpid, module.spawn_make

        def joined(pid, flags):
            result = wait(pid, flags)
            if result[0] and not Path("at-join").exists():
                put("at-join")
                mark("advance")
            return result

        def observe_spawn(make, target, mask):
            put(target + ".spawn")
            return spawn(make, target, mask)

        os.waitpid, module.spawn_make = joined, observe_spawn
    elif phase == "binding":
        original = module.bind_parent
        def bind(expected):
            put("at-fork")
            mark("advance")
            return original(expected)
        module.bind_parent = bind
    elif phase:
        configure_gate(phase)
    if prepare:
        prepare(module)
    status = module.main([program, *SIDES])
    if successor and status == 0:
        os.execlp("make", "make", "successor")
    os._exit(status)


def launch(program="make", **kwargs):
    pid = os.fork()
    if pid == 0:
        try:
            put("gate.pid", os.getpid())
            run_gate(program, **kwargs)
        except BaseException:
            os._exit(212)
    return pid


def finish(pid):
    statuses = {}

    def finished():
        child, status = os.waitpid(pid, os.WNOHANG)
        if child:
            statuses[pid] = os.waitstatus_to_exitcode(status)
        return child

    until(finished, "gate did not finish after its sides")
    require(not children(), "gate returned with fixture children")
    return statuses[pid], Path("log").read_bytes()


def status_make():
    # GNU make maps recipe failures to 2. This make adapter first runs the real
    # scratch target, then gives its own wait status to the guard.
    Path("side-make").write_text("""#!/bin/bash
echo "$$" > "$1.adapter"
make "$1" || exit $?
IFS= read -r how < "$1.result"
case "$how" in
  TERM|KILL) kill -"$how" "$$" ;;
  *) exit "$how" ;;
esac
""")
    Path("side-make").chmod(0o755)
    script = ': > $@.ready; read finish < $@.release'
    makefile(script, script)
    for side in SIDES:
        os.mkfifo(side + ".release")


def release(side):
    def send():
        try:
            fd = os.open(side + ".release", os.O_WRONLY | os.O_NONBLOCK)
        except OSError as exc:
            if exc.errno == errno.ENXIO:  # The recipe has not opened the reader yet.
                return False
            raise
        try:
            os.write(fd, b"go\n")
        finally:
            os.close(fd)
        return True
    until(send, "side did not accept release")


def status_case(failures, early, ignored=False):
    status_make()
    for side, code in zip(SIDES, failures):
        Path(side + ".result").write_text(f"{code}\n")
    pid = launch("./side-make", ignored=ignored)
    for side in SIDES:
        mark(side + ".ready")
    release(SIDES[early])
    leader = pid_in(SIDES[early] + ".adapter")
    until(lambda: gone(leader), "first released make did not exit")
    if early or not failures[0]:
        release(SIDES[1 - early])
    status, _ = finish(pid)
    expected = failures[0] or failures[1]
    expected = {"TERM": 143, "KILL": 137}.get(expected, expected)
    if ignored:
        require(status == expected, "inherited ignored SIGCHLD lost the make status")
    elif all(failures):
        require(status == expected, "first failure lost priority")
    else:
        require(status == expected, "make exit or signal status changed")


def left(mode):
    makefile(":", recipe(mode, "second"))
    with Path("Makefile").open("a") as rules:
        rules.write("successor:\n\t@: > later-step\n")
    pid = launch(settle=0.25, successor=True)
    helper = pid_in("helper.pid")
    status, log = finish(pid)
    require(status == 125, "unjoined live child accepted")
    require(re.search(rb"check-gate: second left pid " + str(helper).encode() +
                      rb" \(python[0-9.]*\)\n", log), "rejection omitted child pid or kernel name")
    require(gone(helper), "rejected child still exists")
    require(not Path("later-step").exists(), "rejected child reached later step")


def settled(mode):
    makefile(":", recipe(mode, "second"))
    pid = launch(phase="settle" if mode == "short" else "")
    helper = pid_in("helper.pid")
    if mode == "short":
        def ready():
            return Path("settling").exists() or os.waitid(
                os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        until(ready, "live helper never entered the settle window")
        require(Path("settling").exists(), "settle window skipped for live helper")
        put("finish-child")
    status, log = finish(pid)
    require(status == 0, "ended or settling child rejected")
    require(gone(helper), "accepted child still exists")
    if mode == "short":
        require(b"last child byte\xff\n" in log, "replay missed the settling child's final write")


def stopping():
    status_make()
    makefile(": > first.ready; read finish < first.release", recipe("stop", "second"))
    Path("first.result").write_text("23\n")
    Path("second.result").write_text("0\n")
    pid = launch("./side-make", grace=2)
    mark("first.ready")
    mark("second.ready")
    release("first")
    until(Path("terminating").exists, "cooperative child did not receive TERM")
    put("finish-write")
    status, log = finish(pid)
    require(status == 23, "cancellation replaced first make's status")
    notice = b"check-gate: stopping second after first failed\n"
    partial, tail = b"partial spool\x00\xff\n", b"graceful last write\n"
    require(notice in log and log.count(partial) == 1 and log.index(notice) < log.index(partial),
            "cancellation lost or reordered the partial spool")
    require(tail in log and log.index(partial) < log.index(tail), "TERM grace lost final write")
    require(gone(pid_in("ignorer.pid")), "TERM-ignoring session survived cancellation")


def signalled(sig):
    makefile(recipe("hold", "first"), 'printf "signal spool\\n"; ' + recipe("hold", "second"))
    pid = launch()
    for side in SIDES:
        mark(side + ".ready")
    os.kill(pid, sig)  # Unreaped coordinator blocked on its synthetic sides.
    status, log = finish(pid)
    require(status == 128 + sig, "coordinator signal status changed")
    require(log.count(b"signal spool\n") == 1, "coordinator signal discarded second output")


def proc_stat(pid):
    # Field 2 (comm) can contain spaces and closing parentheses.
    try:
        fields = Path(f"/proc/{pid}/stat").read_bytes().rsplit(b")", 1)[1].split()
        return Proc(pid, int(fields[1]), int(fields[19]), fields[0])
    except (OSError, IndexError, ValueError):
        return None


def living(stat):
    return stat is not None and stat.state not in (b"Z", b"X", b"x")


def recorded_child(name, parent):
    stat = proc_stat(pid_in(name))
    require(living(stat) and stat.parent == parent.pid, STALE)
    return stat


def kill_recorded(child, parent):
    # Pin the kernel target before rechecking; even an exit just before the send
    # cannot redirect this signal to a recycled PID.
    try:
        fd = os.pidfd_open(child.pid)
        try:
            actual, owner = proc_stat(child.pid), proc_stat(parent.pid)
            require(living(actual) and (actual.parent, actual.start) == (parent.pid, child.start)
                    and living(owner) and owner.start == parent.start, STALE)
            signal.pidfd_send_signal(fd, signal.SIGKILL)
        finally:
            os.close(fd)
    except OSError:
        require(False, STALE)


def loss(who, when, ignore=()):
    serial = when == "serial-join"
    if serial:
        makefile(":", ":")
    else:
        makefile(recipe("hold", "first"), recipe("hold", "second"))
    phase = "new-guard" if who == "guard" and when == "before" else when
    owner = os.fork()
    if owner == 0:
        try:
            gate = launch(phase=phase, ignore=ignore, serial=serial)
            _, status = os.waitpid(gate, 0)
            put("gate.status", os.waitstatus_to_exitcode(status))
        finally:
            os._exit(0)
    owner_stat = proc_stat(owner)
    require(living(owner_stat), STALE)
    gate_stat = recorded_child("gate.pid", owner_stat)
    gate = gate_stat.pid
    if phase == "during":
        for side in SIDES:
            mark(side + ".ready")
    else:
        mark("at-join" if serial else "at-fork")
        if phase == "new-guard":
            mark("at-guard")
        elif phase == "between":
            mark("first.ready")
    if who == "guard":
        kill_recorded(recorded_child("guard-1.pid", gate_stat), gate_stat)
    elif who == "script":
        kill_recorded(gate_stat, owner_stat)
    else:
        os.kill(owner, signal.SIGKILL)  # Direct unreaped child from our own fork.
    if who == "parent":
        os.waitpid(owner, 0)  # Parent death and reparenting precede releasing the gate.
    put("advance")
    statuses = {}
    until(lambda: reap(statuses), "loss of owner left the fixture running")
    if serial:
        require(not Path("second.spawn").exists(), "serial parent loss after join launched second")
        require(statuses.get(gate) == 128 + signal.SIGTERM, "serial parent loss after join lost TERM status")
    elif who == "parent":
        require(statuses.get(gate, 0) != 0, "parent death allowed gate success")
    elif who == "script":
        require(pid_in("gate.status") == -signal.SIGKILL, "script loss allowed gate success")
    else:
        require(pid_in("gate.status") == 125, "guard death did not fault the gate")
    if who != "guard" and when in ("before", "binding", "between"):
        require(not Path("second.ready").exists(), "owner loss started the unlaunched second side")
        if when != "between":
            require(not Path("first.ready").exists(), "owner loss started the unlaunched first side")
    for name in ("gate.pid", "guard-1.pid", "guard-2.pid", "first.ready", "second.ready"):
        require(not Path(name).exists() or gone(pid_in(name)), "loss of owner left a recorded pid")


def ignored_entry(ignore, serial):
    # Capture SigIgn in the recipe shell, before the fixture's Python starts.
    snapshot = ('while IFS=: read -r name bits; do case "$$name" in '
                'SigIgn) echo "$$bits" > $@.mask; break;; esac; done < /proc/self/status; ')
    makefile(*(snapshot + recipe("barrier", side) for side in SIDES))
    for side in SIDES:
        put(side + ".release")
    require(finish(launch(ignore=ignore, serial=serial, entry="plain"))[0] == 0,
            "plain make signal reference failed")
    reference = [Path(side + ".mask").read_bytes() for side in SIDES]
    require(all(int(mask, 16) & (1 << (sig - 1)) for mask in reference for sig in ignore),
            "plain make recipe lost its inherited ignores")
    for side in SIDES:
        for suffix in (".ready", ".release", ".done", ".mask"):
            Path(side + suffix).unlink()
    gate = launch(ignore=ignore, serial=serial, entry="script")
    mark("first.ready")
    if not serial:
        mark("second.ready")
    for sig in ignore:
        os.kill(gate, sig)  # Unreaped direct child at its live recipe barrier.
    for side in SIDES:
        put(side + ".release")
    status, _ = finish(gate)
    require(status == 0 and all(Path(side + ".done").exists() for side in SIDES),
            "ignored signal interrupted the gate")
    require([Path(side + ".mask").read_bytes() for side in SIDES] == reference,
            "recipe ignored set differs from plain make")


def term_with_ignores(ignore, serial, active):
    makefile(*(recipe("barrier", side) for side in SIDES))
    if active == "second":
        put("first.release")  # Serial route can receive TERM while either side runs.
    gate = launch(ignore=ignore, serial=serial, entry="script")
    mark(active + ".ready")
    if not serial:
        mark("second.ready")
    os.kill(gate, signal.SIGTERM)  # Unreaped direct CLI child with held recipes.
    require(finish(gate)[0] == 128 + signal.SIGTERM, "TERM lost with inherited ignores")
    require(not Path(active + ".done").exists() and not Path("second.done").exists(),
            "TERM allowed a held recipe to finish")
    if serial and active == "first":
        require(not Path("second.ready").exists(), "TERM allowed the next serial side to start")


def unreadable_child(ends):
    spec = importlib.util.spec_from_file_location("guard_at_deadline", GATE)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    reader, writer = os.pipe()
    pid = os.fork()
    if not pid:
        os.close(writer)
        os.read(reader, 1)
        os._exit(0)
    os.close(reader)
    seen = []

    class ExitingName(io.FileIO):
        def read(self, *args):
            seen.append(self.name)
            os.write(writer, b"x")
            until(lambda: os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT),
                  "deadline fixture child did not end")
            raise ProcessLookupError(self.name)

    def missing(path, *args, **kwargs):
        if path != f"/proc/{pid}/comm":
            return open(path, *args, **kwargs)
        if ends:
            return ExitingName(path, "rb")  # Real proc file opens while the child lives.
        seen.append(path)
        raise FileNotFoundError(path)

    module.open = missing
    try:
        with tempfile.TemporaryFile() as report:
            try:
                result = module.survivors(report.fileno())
            except OSError:
                require(False, "unreadable child name faulted the guard")
            report.seek(0)
            require(len(seen) == 1, "deadline fixture did not read the child name")
            if ends:
                require(not result and not report.read(), "ended child reported at the deadline")
            else:
                require(result and report.read() == f"R {pid} ?\n".encode(),
                        "living child lost its unreadable-name report")
    finally:
        os.close(writer)


def stale_loss(who, mismatch):
    # A negative control drives the actual loss call site. Trap both send APIs so
    # even a regression that skips the proof cannot deliver a signal in this row.
    from unittest.mock import patch
    original = proc_stat
    target = Path("gate.pid" if who == "script" else "guard-1.pid")
    sampled = False

    def changed_stat(pid):
        nonlocal sampled
        stat = original(pid)
        if stat and target.exists() and pid == int(target.read_text()):
            if sampled:
                if mismatch == "parent":
                    return stat._replace(parent=0)
                return stat._replace(start=stat.start + 1)
            sampled = True
        return stat

    def unexpected(*args, **kwargs):
        require(False, "loss sent KILL without proving the recorded pid")

    with patch.dict(globals(), proc_stat=changed_stat), patch.object(os, "kill", unexpected), \
            patch.object(signal, "pidfd_send_signal", unexpected):
        try:
            loss(who, "during")
        except Failure as exc:
            if str(exc) == "check-gate test: " + STALE:
                return
            raise
        require(False, "loss accepted a stale victim")



def gate_module():
    spec = importlib.util.spec_from_file_location('check_gate', GATE)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def production_timings():
    gate = gate_module()
    require(gate.SETTLE == 10, 'production settle window differs from ten seconds')
    require(gate.GRACE == 2, 'production grace period differs from two seconds')


def retired_make():
    from unittest.mock import patch
    gate = gate_module()
    # The second result represents a later adopted child with the same PID.
    leader = 123
    waits = iter([(leader, 0), (leader, 23 << 8)])
    tick = [0]

    def wait(pid, flags):
        try:
            result = next(waits)
        except StopIteration:
            raise ChildProcessError from None
        tick[0] += gate.SETTLE + 1
        return result

    life, cancel = os.pipe()
    try:
        with tempfile.TemporaryFile() as report, patch.object(gate.os, 'waitpid', wait), \
                patch.object(gate, 'bind_parent', return_value=True), \
                patch.object(gate, 'prctl'), patch.object(gate, 'stop_children'), \
                patch.object(gate, 'spawn_make', return_value=leader), \
                patch.object(gate.time, 'monotonic', side_effect=lambda: tick[0]), \
                patch.object(gate, 'survivors', return_value=True) as expired:
            status = gate.guard('unused', 'first', (), None, life, report.fileno(), os.getppid())
            report.seek(0)
            require(status == 0 and report.read() == b'S 0\n',
                    'adopted child with retired make PID changed the status')
            require(expired.call_count == 1, 'retired make PID restarted the settle window')
    finally:
        os.close(cancel)
        os.close(life)


def malformed_record(record, make_status):
    # Substitute only the second guard's wire output, after the make really ran.
    def prepare(module):
        original = module.guard

        def guard(make, target, mask, spool, life, report, parent):
            if target == 'first':
                return original(make, target, mask, spool, life, report, parent)
            with tempfile.TemporaryFile() as actual:
                result = original(make, target, mask, spool, life, actual.fileno(), parent)
                actual.seek(0)
                if actual.read() != b'S %d\n' % make_status:
                    return 213
                put('substituted')
                os.write(report, record)
                return result

        module.guard = guard

    write_adapter('case "$1" in first) exit 0;; second) exit %d;; esac' % make_status)
    status, log = finish(launch('./side-make', prepare=prepare))
    require(Path('substituted').exists(), 'guard record fixture missed the real status')
    require(status == 125 and b'check-gate: runner fault\n' in log.splitlines(keepends=True),
            'malformed guard record accepted: %r with make status %d' % (record, make_status))


def write_adapter(body):
    adapter = Path('side-make')
    adapter.write_text('#!/bin/sh\n' + body + '\n')
    adapter.chmod(0o755)


def fixture_adapter(mode):
    write_adapter('exec ' + shlex.join([sys.executable, '-B', str(HERE), 'fixture', mode]) + ' "$1"')


def parent_poll(serial):
    # Give the first make a barrier. On the parallel route stop the coordinator
    # just after the first guard fork, before it may launch the second guard.
    fixture_adapter('barrier')

    def prepare(module):
        original_prctl = module.prctl
        coordinator = os.getpid()
        original_fork = os.fork

        def prctl(option, value):
            if option == 1:
                put('pdeath-failed-' + str(os.getpid()))
                raise OSError(errno.EPERM, 'injected parent death failure')
            return original_prctl(option, value)

        def first_fork():
            child = original_fork()
            if child and coordinator == os.getpid() and not Path('between-forks').exists():
                put('between-forks')
                mark('continue')
            return child

        module.prctl = prctl
        if not serial:
            os.fork = first_fork

    owner = os.fork()
    if owner == 0:
        try:
            gate = launch('./side-make', serial=serial, prepare=prepare)
            os.waitpid(gate, 0)
        finally:
            os._exit(0)
    gate = recorded_child('gate.pid', proc_stat(owner))
    mark('first.ready')
    require(Path('pdeath-failed-' + str(gate.pid)).exists(),
            'parent-death registration was not attempted')
    if not serial:
        mark('between-forks')
    os.kill(owner, signal.SIGKILL)
    os.waitpid(owner, 0)  # Reparenting has completed before either barrier opens.
    put('continue')
    put('first.release')
    put('second.release')
    status = {}
    until(lambda: reap(status), 'owner polling left a make running')
    require(not Path('second.ready').exists(), 'parent loss without PDEATHSIG started the second side')
    require(status.get(gate.pid, 0) != 0, 'parent loss without PDEATHSIG returned success')


def caller_child(direct):
    fixture_adapter('barrier')

    def trap(module):
        pid = pid_in('caller.pid')
        original = os.kill

        def kill(target, sig):
            if target == pid:
                put('caller-signalled')
                raise OSError(errno.EPERM, 'signal to caller child')
            return original(target, sig)

        os.kill = kill

    gate = launch('./side-make', prior_child=True, entry='script' if direct else None, prepare=trap)
    child = pid_in('caller.pid')
    mark('first.ready')
    put('first.release')
    mark('second.ready')
    put('second.release')
    until(lambda: os.waitid(os.P_PID, gate, os.WEXITED | os.WNOHANG | os.WNOWAIT),
          'gate waited for caller-owned child')
    _, raw = os.waitpid(gate, 0)
    require(not Path('caller-signalled').exists(), 'gate requested a signal for caller-owned child')
    require(living(proc_stat(child)), 'gate terminated caller-owned child')
    require(os.waitstatus_to_exitcode(raw) == 0 and
            b'check-gate: running serially' in Path('log').read_bytes() and
            all(Path(side + '.done').exists() for side in SIDES) and
            not Path('caller-overlap').exists(), 'existing child did not select serial execution')
    put('caller.release')
    require(os.waitpid(child, 0)[1] == 0, 'caller-owned child lost its release')


def chain_fixture(side):
    if side == 'first':
        mark('start-stop')
        os._exit(23)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    generation = 0
    while True:
        pid = os.getpid()
        put('chain.' + str(generation), pid)
        mark('term.' + str(pid))
        if generation == 6:
            signal.pause()
        if os.fork() != 0:
            os._exit(0)
        generation += 1


def late_children():
    fixture_adapter('chain')

    def observe(module):
        from types import SimpleNamespace
        original = os.kill
        after_deadline = None

        def monotonic():
            # Advance just the guard's clock when the second handoff finishes.
            # A descheduled fixture cannot accidentally use up the first grace.
            if after_deadline is None:
                return 0.0
            return module.GRACE + 1 + (time.monotonic() - after_deadline)

        def kill(pid, sig):
            nonlocal after_deadline
            original(pid, sig)
            if sig != signal.SIGTERM:
                return
            put('term.' + str(pid))
            if after_deadline is None and pid != pid_in('chain.0'):
                # The kernel can adopt the successor before it publishes chain.1.
                # Its TERM has already been delivered, so publication can finish.
                require(pid == pid_in('chain.1'), 'stop observed an unexpected successor')
                mark('chain.2')
                after_deadline = time.monotonic()

        module.time = SimpleNamespace(monotonic=monotonic, sleep=time.sleep)
        module.POLL = .002
        os.kill = kill

    gate = launch('./side-make', settle=2, grace=2, prepare=observe)
    mark('chain.0')
    start = time.monotonic()
    put('start-stop')
    status, _ = finish(gate)
    elapsed = time.monotonic() - start
    require(status == 23 and elapsed < 6, 'adopted process chain exceeded six-second stop bound')
    require(Path('chain.2').exists(), 'stop fixture did not exercise late adoption')
    late = pid_in('chain.2')
    require(not Path('term.' + str(late)).exists(), 'late adopted child received fresh TERM grace')
    require(all(gone(int(path.read_text())) for path in Path('.').glob('chain.*')),
            'adopted process chain survived gate return')


def spool_fault(which, make_status):
    makefile(':', 'printf x; exit %d' % make_status)

    def inject(module):
        if which == 'sync':
            def fsync(fd):
                raise OSError(errno.EIO, 'injected spool sync failure')
            module.os.fsync = fsync
        else:
            original = module.replay

            class ShortRead:
                def __init__(self, spool):
                    self.spool = spool

                def __getattr__(self, name):
                    return getattr(self.spool, name)

                def read(self, count):
                    return b''

            module.replay = lambda spool: original(ShortRead(spool))

    status, log = finish(launch(prepare=inject))
    require(status == 125 and b'check-gate: runner fault\n' in log.splitlines(keepends=True),
            'spool %s failure did not fault after make status %d' % (which, make_status))


def spool_bytes(size):
    import hashlib

    Path('payload').write_bytes((bytes(range(256)) * (size // 256 + 1))[:size])
    makefile(':', 'cat payload')
    expected = Path('payload').read_bytes()
    status, log = finish(launch())
    payload, tail = log[:size], log[size:]
    require(status == 0 and len(payload) == size and
            hashlib.sha256(payload).digest() == hashlib.sha256(expected).digest() and
            re.fullmatch(rb'\ncheck-gate: first [0-9]+s, second [0-9]+s\n', tail),
            'spool bytes or framing differ for %d bytes' % size)


def spool_umask(mask):
    # Check the descriptor too: a privileged process can reopen it despite a restrictive mode.
    check = 'import os; print("owner bits", os.fstat(1).st_mode & 0o600)'
    second = 'echo second $$(umask); ' + shlex.join((sys.executable, '-c', check))
    makefile('echo first $$(umask)', second)
    status, log = finish(launch(prepare=lambda module: os.umask(mask)))
    require(status == 0, 'spool failed under umask %04o (status %s)' % (mask, status))
    require(b'owner bits %d\n' % 0o600 in log, 'spool lacks owner read/write under umask %04o' % mask)
    for side in SIDES:
        match = re.search(rb'^' + side.encode() + rb' ([0-7]+)$', log, re.M)
        require(match and int(match[1], 8) == mask, '%s output or inherited umask %04o differs' % (side, mask))


def spool_fds():
    makefile(':', recipe('write-only', 'second'))
    status, log = finish(launch())
    require(status == 0 and b'spool descriptors verified\n' in log.splitlines(keepends=True),
            'second side could read its output or lost append mode')


def make_state(serial):
    makefile(*(recipe('make-state', side) for side in SIDES))
    # GNU make changes its signal mask while waiting for a recipe. Observe its
    # incoming mask as well so those internal transitions cannot hide a lost bit.
    adapter = Path("inspect-make")
    adapter.write_text("#!" + sys.executable + "\n" + """import os
from pathlib import Path
import signal
import sys
mask = next(row.split()[1] for row in Path('/proc/self/status').read_text().splitlines()
            if row.startswith('SigBlk:'))
for target in sys.argv[1:]:
    Path(target + '.incoming').write_text(mask)
for sig in (signal.SIGPIPE, signal.SIGXFSZ):
    signal.signal(sig, signal.SIG_DFL)
os.execvp('make', ['make', *sys.argv[1:]])
""")
    adapter.chmod(0o755)
    config = dict(ignore=(signal.SIGHUP,), blocked=(signal.SIGTERM,))
    require(finish(launch('./inspect-make', entry='plain', **config))[0] == 0,
            'plain make signal snapshot failed')
    refs = [Path(side + '.state').read_text().splitlines() for side in SIDES]
    masks = [Path(side + '.incoming').read_text() for side in SIDES]
    for side, state, mask in zip(SIDES, refs, masks):
        require(len(state) == 4 and state[0] in ('make', 'gmake') and
                int(mask, 16) & (1 << (signal.SIGTERM - 1)) and
                int(state[2], 16) & (1 << (signal.SIGHUP - 1)),
                'plain make parent snapshot missing blocked or ignored signal')
        Path(side + '.state').unlink()
        Path(side + '.incoming').unlink()
    require(finish(launch('./inspect-make', serial=serial, entry='script', **config))[0] == 0,
            'wrapped make signal snapshot failed')
    require([Path(side + '.incoming').read_text() for side in SIDES] == masks,
            'make did not inherit the initial blocked mask')
    for side, reference in zip(SIDES, refs):
        current = Path(side + '.state').read_text().splitlines()
        require(current[:3] == reference[:3], 'make parent signal sets differ from plain make')
        require(current[3:] == reference[3:], 'recipe process group differs from plain make')


def cases(group):
    if group == "protocol":
        yield production_timings, ()
        yield retired_make, ()
        for record in (b"S 0\nS 23\n", b"S 256\n", b"S 999\n", b"S 0", b"other\nS 0\n"):
            for status in (0, 23):
                yield malformed_record, (record, status)
        for status in (0, 23):
            yield malformed_record, ((b'S %d\n' % status) * 2, status)
    elif group == "ownership":
        for serial in (True, False):
            yield parent_poll, (serial,)
            yield make_state, (serial,)
        for direct in (True, False):
            yield caller_child, (direct,)
    elif group == "late-stop":
        yield late_children, ()
    elif group == "spool":
        yield spool_fds, ()
        for mask in (0o022, 0o077, 0o177, 0o200, 0o777):
            yield spool_umask, (mask,)
        for status in (0, 1):
            yield spool_fault, ("sync", status)
        yield spool_fault, ("size", 0)
        for size in (1, 9 * 1024 * 1024 + 1):
            yield spool_bytes, (size,)
    elif group == "status":
        for side in range(2):
            for code in (1, 2, 23, 255, "TERM", "KILL"):
                for early in range(2):
                    failures = [0, 0]
                    failures[side] = code
                    yield status_case, (failures, early)
        yield status_case, ([23, 2], 1)
    elif group == "ignored-chld":
        yield status_case, ([0, 23], 0, True)
    elif group == "left":
        for mode in ("same", "session", "closed"):
            yield left, (mode,)
    elif group == "settled":
        for mode in ("short", "joined", "ended"):
            yield settled, (mode,)
    elif group == "stop":
        yield stopping, ()
    elif group == "deadline":
        for ends in (True, False):
            yield unreadable_child, (ends,)
    elif group == "ignored-entry":
        for ignore in ((signal.SIGINT, signal.SIGQUIT), (signal.SIGHUP,), (signal.SIGTERM,)):
            for serial in (False, True):
                yield ignored_entry, (ignore, serial)
                if signal.SIGTERM not in ignore:
                    yield term_with_ignores, (ignore, serial, "first")
                    if serial:
                        yield term_with_ignores, (ignore, True, "second")
        yield loss, ("parent", "during", (signal.SIGTERM,))
        yield loss, ("parent", "serial-join", (signal.SIGTERM,))
    elif group == "loss-identity":
        yield stale_loss, ("script", "start")
        yield stale_loss, ("guard", "parent")
    elif group == "signals":
        for sig in CONTROL:
            yield signalled, (sig,)
    else:
        require(group in ("loss-parent", "loss-script", "loss-guard"), "unknown process test group")
        if group == "loss-parent":
            yield loss, ("parent", "binding")
        for when in ("before", "between", "during"):
            yield loss, (group.split("-")[1], when)


def main(groups):
    supervise()
    start = Path.cwd()
    for group in groups or ("protocol", "ownership", "late-stop", "spool", "ignored-chld", "status", "left", "settled", "stop", "signals",
                            "loss-parent", "loss-script", "loss-guard", "loss-identity", "deadline",
                            "ignored-entry"):
        for function, args in cases(group):
            with tempfile.TemporaryDirectory() as directory:
                os.chdir(directory)
                try:
                    function(*args)
                finally:
                    cleanup()
                    os.chdir(start)


def run_groups(groups):
    try:
        if groups[:1] == ["fixture"]:
            fixture(*groups[1:])
        else:
            main(groups)
        return 0
    except Failure as exc:
        print(exc, file=sys.stderr)
    except Exception:
        print("check-gate test: unexpected fixture error", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.dont_write_bytecode = True
    if not sys.platform.startswith("linux"):
        print("check-gate test: the process tests need Linux", file=sys.stderr)
        sys.exit(1)
    if sys.argv[1:2] == ["fixture"]:
        sys.exit(run_groups(sys.argv[1:]))
    entry = runpy.run_path(str(HERE.with_name("check-gate-test.py")))
    sys.exit(entry["isolated"](sys.argv[1:], run_groups))
