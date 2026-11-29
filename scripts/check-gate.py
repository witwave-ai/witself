"""Run two make targets, keeping the first live and replaying the second after join."""
from contextlib import ExitStack, suppress
import ctypes
import os
import re
import select
import signal
import sys
import tempfile
import time

HANDLED = tuple(s for s in signal.Signals if s.name in ('SIGHUP', 'SIGINT', 'SIGTERM', 'SIGQUIT'))
TARGET = re.compile(r'[A-Za-z0-9_.][A-Za-z0-9_.-]*')
MAKE_ENV = os.environ
SETTLE, GRACE, POLL = 10, 2, 0.01
interrupted = 0


def remember_signal(number, _frame):
    global interrupted
    interrupted = interrupted or number


def mode(flags):
    limited = False
    # GNU make escapes blanks in option arguments. Quotes are literal bytes.
    for i, word in enumerate(re.findall(r'(?:\\.|[^\s\\])+', flags)):
        if word == '--':
            break
        if word.startswith('--'):
            option = word.partition('=')[0]
            if any(name.startswith(option) for name in ('--dry-run', '--just-print', '--recon', '--question', '--touch')):
                return 'refuse'
            limited |= any(name.startswith(option) for name in
                           ('--jobs', '--load-average', '--max-load', '--jobserver-auth', '--jobserver-fds'))
        elif word.startswith('-') or (i == 0 and '=' not in word):
            for flag in word.lstrip('-'):
                if flag in 'nqt':
                    return 'refuse'
                limited |= flag in 'jl'
                if flag in 'CEfIjlOoW':
                    break  # Attached operand ends a short-option cluster.
    return 'serial' if limited else 'overlap'


def write_all(fd, data):
    while data:
        try:
            if not (count := os.write(fd, data)):
                raise OSError("short write")
            data = data[count:]
        except BlockingIOError:
            poll = select.poll()
            poll.register(fd, select.POLLOUT)
            poll.poll()


def line(message, fd=2):
    data = b'check-gate: ' + message.encode('ascii') + b'\n'
    if fd == 2:
        with suppress(OSError):
            return write_all(2, data)
    write_all(1, data)


def replay(spool):
    os.fsync(spool.fileno())
    spool.seek(0)
    copied = 0
    tail = b''
    while block := spool.read(65536):
        write_all(1, block)
        copied += len(block)
        tail = block[-1:]
    if copied != os.fstat(spool.fileno()).st_size:
        raise OSError('incomplete spool')
    if tail and tail != b'\n':
        write_all(1, b'\n')


def prctl(option, value):
    call = ctypes.CDLL(None, use_errno=True).prctl
    call.argtypes = [ctypes.c_int] + [ctypes.c_ulong] * 4
    call.restype = ctypes.c_int
    if call(option, value, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), "prctl")


def bind_parent(expected_pid):
    with suppress(OSError):  # PR_SET_PDEATHSIG supplements the poll and lifetime pipe.
        prctl(1, signal.SIGTERM)
    return os.getppid() == expected_pid


def spawn_make(make, target, mask, spool_fd=None):
    actions = []
    if spool_fd is not None:
        actions = [(os.POSIX_SPAWN_DUP2, spool_fd, 1), (os.POSIX_SPAWN_DUP2, spool_fd, 2),
                   (os.POSIX_SPAWN_OPEN, 0, os.devnull, os.O_RDONLY, 0)]
    ignored = {s for s in HANDLED if signal.getsignal(s) == signal.SIG_IGN}
    defaults = signal.valid_signals() - {signal.SIGKILL, signal.SIGSTOP} - ignored
    return os.posix_spawnp(make, [make, target], MAKE_ENV, file_actions=actions,
                           setsigdef=defaults, setsigmask=mask)


def child_pids():
    # Only this single-threaded reaper can release these PID numbers.
    with open("/proc/thread-self/children", "rb") as children:
        return [int(pid) for pid in children.read().split()]


def has_children():
    try:
        os.waitid(os.P_ALL, 0, os.WEXITED | os.WNOHANG | os.WNOWAIT)
    except ChildProcessError:
        return False
    return True  # A live or waitable child belongs to the caller.


def stop_children():
    cutoff = time.monotonic() + GRACE
    deadlines = {}
    while True:
        try:
            reaped, _ = os.waitpid(-1, os.WNOHANG)
        except ChildProcessError:
            return
        deadlines.pop(reaped, None)
        now = time.monotonic()
        for pid in child_pids():
            if pid not in deadlines and now < cutoff:
                os.kill(pid, signal.SIGTERM)
                deadlines[pid] = now + GRACE
            elif now >= deadlines.get(pid, cutoff):
                os.kill(pid, signal.SIGKILL)
        if not reaped:
            time.sleep(POLL)


def survivors(report):
    rejected = False
    for pid in child_pids():
        name = b"?"
        with suppress(OSError), open(f"/proc/{pid}/comm", "rb") as comm:
            name = re.sub(rb"[^A-Za-z0-9_.-]", b"?", comm.read().removesuffix(b"\n")[:15])
        # Decide *after* the name lookup. A zombie (even with a readable name) has ended.
        try:
            if os.waitpid(pid, os.WNOHANG)[0]:
                continue
        except ChildProcessError:
            continue
        os.write(report, b"R %d %s\n" % (pid, name or b"?"))
        rejected = True
    return rejected


def guard(make, target, mask, spool_fd, life_read, report_write, expected_pid):
    try:
        watch = select.poll()
        watch.register(life_read, select.POLLIN)
        attached = bind_parent(expected_pid)
        prctl(36, 1)  # PR_SET_CHILD_SUBREAPER, before the make exists.
        status = None
        if attached and not interrupted and not watch.poll(0):
            leader = spawn_make(make, target, mask, spool_fd)
            while not interrupted and not watch.poll(0):
                try:
                    pid, raw = os.waitpid(-1, os.WNOHANG)
                except ChildProcessError:
                    if status is None:
                        raise  # A missing make status is a guard fault.
                    break
                if pid == leader:
                    leader = None
                    code = os.waitstatus_to_exitcode(raw)
                    status = code if code >= 0 else 128 - code
                    os.write(report_write, b"S %d\n" % status)
                    deadline = time.monotonic() + SETTLE
                if status is not None and time.monotonic() >= deadline and survivors(report_write):
                    break
                if not pid:
                    watch.poll(max(1, int(POLL * 1000)))
        stop_children()
        if status is None:
            os.write(report_write, b"S 143\n")  # Cancelled before make exited.
        return 125 if interrupted else 0
    except (OSError, ValueError):
        stop_children()
        return 125  # Missing status or a nonzero guard exit is a runner fault.

class Side:
    def __init__(self, name, stack):
        self.name = name
        self.started = self.seconds = self.pid = self.status = None
        self.fault = False
        self.life, self.cancel = self.pipe(stack)
        self.report, self.send = self.pipe(stack)

    @staticmethod
    def pipe(stack):
        return [stack.enter_context(os.fdopen(fd, mode, buffering=0))
                for fd, mode in zip(os.pipe(), ('rb', 'wb'))]

    def receive(self):
        # The sole writer emits atomic, newline-terminated records shorter than PIPE_BUF.
        record = self.report.readline()
        if not record:
            self.fault |= os.waitpid(self.pid, 0)[1] != 0 or self.status is None
            self.pid, self.seconds = None, int(time.monotonic() - self.started)
            self.report.close()
        elif (self.status is None and re.fullmatch(rb'S [0-9]{1,3}\n', record)
              and (status := int(record[2:])) <= 255):
            self.status = status
        elif match := re.fullmatch(rb'R (\d+) ([ -~]{1,15})\n', record):
            pid, name = (field.decode('ascii') for field in match.groups())
            self.fault = True
            line(f'{self.name} left pid {pid} ({name})')
        else:
            self.fault = True


def stop_signal(parent):
    if os.getppid() != parent:
        remember_signal(signal.SIGTERM, None)
    return interrupted


def overlap(make, names, mask, spool, stack, watched_parent):
    writer = stack.enter_context(open(f'/proc/self/fd/{spool.fileno()}', 'ab', buffering=0))
    sides = first, second = [Side(name, stack) for name in names]
    parent = os.getpid()
    try:
        for side in sides:
            if stop_signal(watched_parent):
                break
            side.started = time.monotonic()
            side.pid = os.fork()
            if side.pid == 0:
                try:
                    for other in sides:
                        other.cancel.close()
                        other.report.close()
                        if other is not side:
                            other.life.close()
                            other.send.close()
                    os._exit(guard(make, side.name, mask, writer.fileno() if side is second else None,
                                   side.life.fileno(), side.send.fileno(), parent))
                finally:
                    os._exit(125)
            side.life.close()
            side.send.close()

        live = {side.report.fileno(): side for side in sides if side.pid}
        poll = select.poll()
        for fd in live:
            poll.register(fd, select.POLLIN)
        while live:
            for fd, _ in poll.poll(20):
                side = live[fd]
                side.receive()
                if side.pid is None:
                    poll.unregister(fd)
                    del live[fd]
            if stop_signal(watched_parent) or any(s.fault for s in sides):
                for side in sides:
                    side.cancel.close()
            elif first.status and second.pid and not second.cancel.closed:
                line(f'stopping {second.name} after {first.name} failed')
                second.cancel.close()
    finally:
        for side in sides:
            side.cancel.close()
            side.report.close()
        for side in sides:
            if side.pid:
                os.waitpid(side.pid, 0)
        stop_children()  # A dead guard's descendants now belong to us.
    if (fault := any(s.fault for s in sides)) and not interrupted:
        line('runner fault')
    replay(spool)
    if all(s.seconds is not None for s in sides):
        line(f'{first.name} {first.seconds}s, {second.name} {second.seconds}s', 1)
    if sig := stop_signal(watched_parent):
        return 128 + sig
    return 125 if fault else first.status or second.status


def serial_run(make, names, mask, watched_parent):
    line('running serially (switch, job limit or unavailable kernel support)')
    for name in names:
        if stop_signal(watched_parent):
            break
        pid = spawn_make(make, name, mask)
        deadline = None
        while not (waited := os.waitpid(pid, os.WNOHANG))[0]:
            if stop_signal(watched_parent) and deadline is None:
                os.kill(pid, signal.SIGTERM)
                deadline = time.monotonic() + GRACE
            elif deadline is not None and time.monotonic() >= deadline:
                os.kill(pid, signal.SIGKILL)
            time.sleep(POLL)
        if not stop_signal(watched_parent) and (code := os.waitstatus_to_exitcode(waited[1])):
            return code if code > 0 else 128 - code
    return 128 + interrupted if interrupted else 0


def main(argv):
    try:
        parent = os.getppid()
        routes = {mode(os.environ.get("MAKEFLAGS", "")), mode(os.environ.get("GNUMAKEFLAGS", ""))}
        valid = len(argv) == 3 and argv[0] and all(map(TARGET.fullmatch, argv[1:]))
        if not valid or 'refuse' in routes:
            line('make execution disabled' if valid else 'usage: MAKE FIRST SECOND')
            return 125
        make, *names = argv
        for sig in HANDLED:
            if signal.getsignal(sig) != signal.SIG_IGN:
                signal.signal(sig, remember_signal)
        signal.signal(signal.SIGCHLD, signal.SIG_DFL)
        mask = signal.pthread_sigmask(signal.SIG_UNBLOCK, (*HANDLED, signal.SIGCHLD))
        serial = 'serial' in routes or os.environ.get('CHECK_INFRA_SERIAL') == '1' or sys.platform != 'linux'
        if sys.platform == 'linux':
            try:
                if not bind_parent(parent):
                    return 128 + signal.SIGTERM
                serial = serial or has_children()
                if not serial:
                    child_pids()
                    prctl(36, 1)  # PR_SET_CHILD_SUBREAPER
            except OSError:
                serial = True
        if serial:
            return serial_run(make, names, mask, parent)
        with ExitStack() as stack:
            os.fstat(1)  # A closed output must never be reused as the spool itself.
            while not os.path.lexists('/proc/self/fd/2'):
                stack.enter_context(open(os.devnull, 'rb'))  # CLOEXEC preserves closed stderr for make.
            spool = stack.enter_context(tempfile.TemporaryFile('w+b', dir=os.environ.get('TMPDIR') or None))
            os.fchmod(spool.fileno(), 0o600)
            write_all(spool.fileno(), b'.')  # Inode allocation alone can succeed on a full tmpfs.
            spool.truncate(0)
            return overlap(make, names, mask, spool, stack, parent)
    except OSError:
        with suppress(OSError):
            line('runner fault')
        return 125


if __name__ == '__main__':
    # CPython can coerce LC_CTYPE before user code starts. Use the exec environment on Linux.
    if sys.platform.startswith('linux') and not os.environ.get('LC_ALL'):
        with suppress(OSError), open('/proc/self/environ', 'rb') as original:
            MAKE_ENV = dict(v.split(b'=', 1) for v in original.read().split(b'\0') if b'=' in v)
    sys.exit(main(sys.argv[1:]))
