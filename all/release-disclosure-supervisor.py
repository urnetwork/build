#!/usr/bin/env python3
"""Hold every process a release disclosure scan starts, beyond the scanner's own exit.

usage: release-disclosure-supervisor.py scan [--native-localizations] <absolute-root> <absolute-matcher> [<absolute-node>]
       release-disclosure-supervisor.py scan --ur-sources <absolute-sidecar-root> <absolute-matcher> <absolute-go>
       release-disclosure-supervisor.py scan-file <format> <absolute-file> <absolute-matcher>
       release-disclosure-supervisor.py fixtures [--matcher=<absolute-sidecarctl>] [--go=<absolute-go>]

scan runs release-disclosure-corpus.py with the same arguments, its standard input this process's (the inventory),
as the leader of a session of its own, with nothing in its environment but the operator's registry
(UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE) and, for --ur-sources, whose go list finds the module and build caches
through them, the Go variables the scanner names (GO_ENVIRONMENT), which the scanner hands go list and never the
matcher. scan-file scans one file a release carries as it stands, such as the
production compute policy's release copy: its inventory, the file in its own directory with its format and digest, is
made here and comes to the scanner on its standard input. The scanner drains each child's process group before it reaps the child; a
cleanup it cannot confirm leaves the child unreaped and fails the scan, and from the scanner's exit the custody of
whatever is left is this process's: it keeps the scanner unreaped, so no other session can take its id, kills every
process still in the scanner's session and every descendant it saw start, also one that left the session for a nested
one, and reaps the scanner only once a census of the process table finds none of them alive. The scanner's exit
status is this process's, and a teardown it cannot confirm is a failure of its own, with one fixed line.

fixtures runs the scanner's and this file's real subprocess fixtures under the same custody, in a private home and
temporary directory with node alone on the path, the only way they run: unittest skips them anywhere else. --matcher
and --go hand the fixtures that need them the real sidecarctl and a real go. The census is printed, and a fixture run
passes only if its tests pass and no process it started outlives it.

macOS has no subreaper, so custody rests on the session and on the census, polled while the child runs: a process
that leaves the session and is orphaned between two polls is not seen. The release's own producers start no such
process; the fixtures here show the census finding one that does, polled in time.

The limits and times are a Settings object's, which default_settings() alone fills in (QD-702).
"""

import dataclasses
import hashlib
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from contextlib import suppress
from pathlib import Path


@dataclasses.dataclass
class Settings:
    """The supervisor's limits and times."""

    # Seconds a scan may run before its session is killed.
    scan_timeout: float
    # Seconds a scan of ur's sources may run before its session is killed: a go list run for each of ur's builds, the
    # first maybe filling a cold module cache, and some two thousand files read.
    ur_sources_timeout: float
    # Seconds the fixture run may take before its session is killed.
    fixtures_timeout: float
    # Seconds between censuses of the process table while the child runs.
    census_interval: float
    # Seconds the teardown may take to find no process alive.
    cleanup_timeout: float
    # Seconds between a round of kills and the next census.
    kill_interval: float
    # Seconds one census may take.
    census_timeout: float
    # One census's bytes.
    max_census_bytes: int
    # Bytes scan-file reads at a time to take a file's digest.
    digest_read_bytes: int


def default_settings():
    """The supervisor's defaults, the only place one is set: a new object on each call."""
    return Settings(
        scan_timeout=600,
        ur_sources_timeout=1800,
        fixtures_timeout=600,
        census_interval=0.1,
        cleanup_timeout=10,
        kill_interval=0.05,
        census_timeout=15,
        max_census_bytes=4 * 1024 * 1024,
        digest_read_bytes=64 * 1024,
    )


REGISTRY_ENV = "UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE"
# Set only by the fixture run, for the fixtures that start real processes.
FIXTURES_ENV = "UR_RELEASE_DISCLOSURE_FIXTURES"
FIXTURES_ISOLATED = "isolated"
# The real matcher a fixture run was given, for the normal-entry fixture that scans with it.
MATCHER_ENV = "UR_RELEASE_DISCLOSURE_MATCHER"
# The real go a fixture run was given, for the fixture that lists a synthetic ur's sources with it.
GO_ENV = "UR_RELEASE_DISCLOSURE_GO"
SCANNER = "release-disclosure-corpus.py"
# The scanner's producer of ur's sources, whose go list takes GO_ENVIRONMENT from the scan's environment.
UR_SOURCES = "--ur-sources"
# The scanner's GO_ENVIRONMENT: where go finds its toolchain, its caches, its env file, the module proxy and checksum
# database and its temporary files, and nothing that turns a module check off.
GO_ENVIRONMENT = ("HOME", "GOROOT", "GOPATH", "GOMODCACHE", "GOCACHE", "GOENV", "GOPROXY", "GOSUMDB", "GOTMPDIR",
                  "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME")
# The real subprocess fixtures, in the order they run.
FIXTURES = (
    "test_release_disclosure_corpus.ChildTests.test_child_output_limits_cover_both_streams",
    "test_release_disclosure_corpus.ChildTests.test_timeout_bounds_a_child_that_never_reads",
    "test_release_disclosure_corpus.ChildTests.test_incomplete_matcher_input_cannot_report_success",
    "test_release_disclosure_corpus.ChildTests.test_child_result_and_diagnostics_are_separate",
    "test_release_disclosure_corpus.ChildTests.test_native_worker_hides_a_noisy_generator_forced_exit",
    "test_release_disclosure_corpus.ChildTests.test_ur_sources_lists_what_each_release_build_compiles",
    "test_release_disclosure_supervisor.CustodyFixtures",
    "test_release_disclosure_supervisor.ReleaseWiringFixtures",
)
TIMEOUT_ERROR = "Production release disclosure scan did not finish in time."
INTERRUPTED_ERROR = "Production release disclosure scan was interrupted."
CLEANUP_ERROR = "Production release disclosure scan could not confirm that its processes ended."
START_ERROR = "Production release disclosure scan could not start."
USAGE = ("usage: release-disclosure-supervisor.py scan [--native-localizations] <absolute-root> <absolute-matcher> "
         "[<absolute-node>]\n       release-disclosure-supervisor.py scan --ur-sources <absolute-sidecar-root> "
         "<absolute-matcher> <absolute-go>\n       release-disclosure-supervisor.py scan-file <format> <absolute-file> "
         "<absolute-matcher>\n       release-disclosure-supervisor.py fixtures [--matcher=<absolute-sidecarctl>] "
         "[--go=<absolute-go>]")
# The fixed line for a file scan-file cannot read.
FILE_ERROR = "Production release disclosure corpus is invalid or unavailable."
# The scanner runs under this interpreter and starts its children with process_group, which Python 3.11 added.
PYTHON_REQUIRED = (3, 11)
PYTHON_ERROR = "Production release disclosure scan needs Python 3.11 or later."
interrupted = False
# Leaders whose teardown was not confirmed, kept unreaped: a Popen object's collection could otherwise reap one and free
# its session's id while processes of the session may still run.
unresolved = []


class CensusFailure(Exception):
    pass


@dataclasses.dataclass(frozen=True)
class Row:
    """One process in a census."""

    pid: int
    ppid: int
    pgid: int
    state: str
    # When it started, as ps prints it: with the pid, its identity across a census and the next.
    started: str


def parse_census(output):
    """The census's rows, by pid; a row ps could not have printed fails it."""
    if not output.endswith(b"\n"):
        raise CensusFailure()
    rows = {}
    for line in output.decode("ascii").splitlines():
        fields = line.split(None, 4)
        if len(fields) != 5 or not all(field.isdigit() for field in fields[:3]):
            raise CensusFailure()
        row = Row(int(fields[0]), int(fields[1]), int(fields[2]), fields[3], " ".join(fields[4].split()))
        if row.pid in rows:
            raise CensusFailure()
        rows[row.pid] = row
    return rows


def take_census(settings):
    """Every process the table holds now, by pid."""
    try:
        result = subprocess.run(
            ["/bin/ps", "-axo", "pid=,ppid=,pgid=,stat=,lstart="],
            env={"LC_ALL": "C"}, stdin=subprocess.DEVNULL, capture_output=True,
            timeout=settings.census_timeout, check=False,
        )
    except (OSError, subprocess.TimeoutExpired, ValueError):
        raise CensusFailure() from None
    if result.returncode or len(result.stdout) > settings.max_census_bytes:
        raise CensusFailure()
    try:
        return parse_census(result.stdout)
    except (UnicodeDecodeError, ValueError):
        raise CensusFailure() from None


def session_of(pid):
    """pid's session, or None where it has ended or cannot be read."""
    try:
        return os.getsid(pid)
    except (ProcessLookupError, PermissionError):
        return None


class Custody:
    """The processes of one child's session, and every descendant seen to start in it or under it."""

    def __init__(self, leader, settings, session=session_of):
        self.leader = leader
        self.settings = settings
        self.session = session
        # pid -> its start, for each process seen in the session or under one seen
        self.tracked = {}
        # how many of them were seen outside the leader's session: nested sessions
        self.nested = set()

    def members(self, rows):
        """The live processes in custody now: the session's, the tracked ones that are still themselves, and their
        descendants, never the leader, which is this process's to reap, nor a zombie."""
        own = {os.getpid()}
        live = {}
        for row in rows.values():
            if row.pid in own or row.pid == self.leader:
                continue
            if self.session(row.pid) == self.leader or self.tracked.get(row.pid) == row.started:
                live[row.pid] = row
        # descendants of what is in custody, and of the leader, to a fixed point
        grown = True
        while grown:
            grown = False
            for row in rows.values():
                if row.pid in live or row.pid in own or row.pid == self.leader:
                    continue
                if row.ppid == self.leader or row.ppid in live:
                    live[row.pid] = row
                    grown = True
        for row in live.values():
            if row.pid not in self.tracked:
                self.tracked[row.pid] = row.started
                if self.session(row.pid) not in (self.leader, None):
                    self.nested.add(row.pid)
        return {pid: row for pid, row in live.items() if not row.state.startswith("Z")}

    def observe(self):
        """One census while the leader runs: what has started joins custody."""
        self.members(take_census(self.settings))

    def drain(self):
        """Kills what is in custody until a census finds none of it alive: True once it does, False past the cleanup
        timeout or when a census fails."""
        deadline = time.monotonic() + self.settings.cleanup_timeout
        while True:
            try:
                live = self.members(take_census(self.settings))
            except CensusFailure:
                return False
            if not live:
                return True
            if time.monotonic() >= deadline:
                return False
            for pid in live:
                with suppress(ProcessLookupError, PermissionError):
                    os.kill(pid, signal.SIGKILL)
            time.sleep(self.settings.kill_interval)


def leader_exited(pid):
    """Whether the leader has exited, leaving it unreaped."""
    return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None


def supervise(command, env, timeout, settings, *, cwd=None, stdin=None, stderr=None):
    """Runs command as the leader of a session of its own and holds custody of what it starts. Answers its exit status
    and its custody where its run and its teardown completed, else None and the fixed line saying why not. A leader
    ended by a signal is a failure: its status says only that it did not exit."""
    if signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL:
        return None, START_ERROR
    signal.signal(signal.SIGCHLD, signal.SIG_DFL)
    try:
        leader = subprocess.Popen(command, env=env, cwd=cwd, stdin=stdin, stderr=stderr, start_new_session=True)
    except (OSError, ValueError):
        return None, START_ERROR
    custody = Custody(leader.pid, settings)
    deadline = time.monotonic() + timeout
    error = None
    try:
        while not leader_exited(leader.pid):
            if interrupted:
                error = INTERRUPTED_ERROR
                break
            if time.monotonic() >= deadline:
                error = TIMEOUT_ERROR
                break
            with suppress(CensusFailure):
                custody.observe()
            time.sleep(settings.census_interval)
    except ChildProcessError:
        unresolved.append(leader)
        return None, CLEANUP_ERROR
    if error is not None:
        # the leader's whole group first, then the session's other groups through the drain
        with suppress(ProcessLookupError, PermissionError):
            os.killpg(leader.pid, signal.SIGKILL)
        stop = time.monotonic() + settings.cleanup_timeout
        while not leader_exited(leader.pid):
            if time.monotonic() >= stop:
                unresolved.append(leader)
                return None, CLEANUP_ERROR
            time.sleep(settings.kill_interval)
    if not custody.drain():
        unresolved.append(leader)
        return None, CLEANUP_ERROR
    status = leader.wait()
    if error is not None:
        return None, error
    if status < 0:
        return None, INTERRUPTED_ERROR
    return status, custody


def scan(args, settings, stdin=None):
    """The scan's entry: the scanner's status where its teardown completed. A scan of ur's sources takes the Go
    variables its go list needs, and its own time."""
    scanner = Path(__file__).resolve().with_name(SCANNER)
    env = {REGISTRY_ENV: os.environ[REGISTRY_ENV]} if REGISTRY_ENV in os.environ else {}
    timeout = settings.scan_timeout
    if args[:1] == [UR_SOURCES]:
        env.update({name: os.environ[name] for name in GO_ENVIRONMENT if name in os.environ})
        timeout = settings.ur_sources_timeout
    status, outcome = supervise(
        [sys.executable, "-I", "-B", str(scanner), *args], env, timeout, settings,
        stdin=sys.stdin if stdin is None else stdin,
    )
    if status is None:
        print(outcome, file=sys.stderr)
        return 1
    return status


def scan_file(args, settings):
    """scan-file's entry: the scan of one file under its own directory, with the inventory made here. The scanner checks
    the file against the digest as it reads it, so a file that changes in between fails the scan."""
    if len(args) != 3 or not args[0] or not all(Path(arg).is_absolute() for arg in args[1:]):
        print(USAGE, file=sys.stderr)
        return 64
    path = Path(args[1])
    digest = hashlib.sha256()
    try:
        with open(path, "rb") as source:
            while chunk := source.read(settings.digest_read_bytes):
                digest.update(chunk)
    except OSError:
        print(FILE_ERROR, file=sys.stderr)
        return 1
    inventory = {"schema": 1, "files": [{"path": path.name, "format": args[0], "sha256": digest.hexdigest()}]}
    with tempfile.TemporaryFile() as manifest:
        manifest.write(json.dumps(inventory).encode())
        manifest.seek(0)
        return scan([str(path.parent), args[2]], settings, stdin=manifest)


def fixtures(args, settings):
    """The fixture run's entry: unittest's status where no process it started outlives it. --matcher gives the
    fixtures the real sidecarctl and --go a real go, each absolute and each at most once; a fixture that needs one it
    was not given is skipped."""
    given = {}
    for arg in args:
        name, separator, value = arg.partition("=")
        if name not in ("--matcher", "--go") or not separator or name in given or not Path(value).is_absolute():
            print(USAGE, file=sys.stderr)
            return 64
        given[name] = value
    node = shutil.which("node")
    if node is None:
        print("The release disclosure fixtures need node on the path.", file=sys.stderr)
        return 1
    here = Path(__file__).resolve().parent
    runtime = Path(tempfile.mkdtemp(prefix="release-disclosure-fixtures."))
    try:
        (runtime / "home").mkdir()
        (runtime / "tmp").mkdir()
        env = {
            "HOME": str(runtime / "home"),
            "TMPDIR": str(runtime / "tmp"),
            "PATH": os.pathsep.join([str(Path(node).resolve().parent), "/usr/bin", "/bin"]),
            FIXTURES_ENV: FIXTURES_ISOLATED,
        }
        if "--matcher" in given:
            env[MATCHER_ENV] = given["--matcher"]
        if "--go" in given:
            env[GO_ENV] = given["--go"]
        bootstrap = ("import sys, unittest; sys.path.insert(0, sys.argv[1]); "
                     "unittest.main(module=None, argv=['unittest', '-v', *sys.argv[2:]])")
        status, outcome = supervise(
            [sys.executable, "-I", "-B", "-c", bootstrap, str(here), *FIXTURES],
            env, settings.fixtures_timeout, settings, cwd=str(runtime), stdin=subprocess.DEVNULL,
        )
    finally:
        shutil.rmtree(runtime, ignore_errors=True)
    if status is None:
        print(outcome, file=sys.stderr)
        return 1
    print(f"census: {len(outcome.tracked)} processes held, {len(outcome.nested)} in nested sessions, none alive after the run",
          file=sys.stderr)
    if runtime.exists():
        print("The fixture run's private directory outlived it.", file=sys.stderr)
        return 1
    return status


def python_supported(version=None):
    """Whether this interpreter can run the scanner."""
    return tuple(sys.version_info if version is None else version)[:2] >= PYTHON_REQUIRED


def main(args, settings=None):
    if settings is None:
        settings = default_settings()
    if not python_supported():
        print(PYTHON_ERROR, file=sys.stderr)
        return 1
    if args[:1] == ["scan"]:
        return scan(args[1:], settings)
    if args[:1] == ["scan-file"]:
        return scan_file(args[1:], settings)
    if args[:1] == ["fixtures"]:
        return fixtures(args[1:], settings)
    print(USAGE, file=sys.stderr)
    return 64


def interrupt(_signum, _frame):
    global interrupted
    interrupted = True


if __name__ == "__main__":
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, interrupt)
    sys.exit(main(sys.argv[1:]))
