"""Neutral fixtures for the release disclosure supervisor.

CensusTests and ReleaseWiringTests need no child. CustodyFixtures start real processes, children that outlive their
parent, leave its session or never end, and the scan itself with a stand-in matcher and, where the fixture run was given
one, the real sidecarctl; ReleaseWiringFixtures run run.sh's scan stage itself in zsh. They run only under
`release-disclosure-supervisor.py fixtures`, which holds every process they start.
"""

import hashlib
import importlib.util
import json
import os
import re
import shutil
import signal
import stat
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

from test_release_disclosure_corpus import ur_makefile


spec = importlib.util.spec_from_file_location(
    "release_disclosure_supervisor", Path(__file__).with_name("release-disclosure-supervisor.py")
)
supervisor = importlib.util.module_from_spec(spec)
spec.loader.exec_module(supervisor)

isolated = unittest.skipUnless(
    os.environ.get(supervisor.FIXTURES_ENV) == supervisor.FIXTURES_ISOLATED,
    "starts real processes: run it with release-disclosure-supervisor.py fixtures",
)


RUN_SH = Path(__file__).with_name("run.sh")
# run.sh's scan stage: its function, the message and the call under the stage's trap.
SCAN_STAGE = re.compile(
    r"(?ms)^release_disclosure_scan \(\) \{\n.*?^error_trap 'release disclosure scan of app localizations and ur'\n"
)
CODEGEN_TRAP = "error_trap 'localizations codegen'\n"


def row(pid, ppid, state="S", started="Tue Dec 8 04:00:00 2026", pgid=None):
    return supervisor.Row(pid, ppid, pid if pgid is None else pgid, state, started)


def census(*rows):
    return {entry.pid: entry for entry in rows}


class CensusTests(unittest.TestCase):
    def test_rows_parse_and_refuse_what_ps_could_not_print(self):
        output = (b"    1     0     1 Ss   Tue Dec  8 04:21:18 2026\n"
                  b"   42     1    42 S    Tue Dec  8 04:22:00 2026\n")
        rows = supervisor.parse_census(output)
        self.assertEqual(rows[42], supervisor.Row(42, 1, 42, "S", "Tue Dec 8 04:22:00 2026"))
        self.assertEqual(sorted(rows), [1, 42])
        for bad in [
            b"1 0 1 Ss\n",
            b"x 0 1 Ss Tue Dec  8 04:21:18 2026\n",
            b"1 0 1 Ss Tue Dec  8 04:21:18 2026",
            b"1 0 1 S Tue Dec  8 04:21:18 2026\n1 0 1 S Tue Dec  8 04:21:18 2026\n",
        ]:
            with self.subTest(bad=bad), self.assertRaises(supervisor.CensusFailure):
                supervisor.parse_census(bad)

    def test_custody_follows_the_session_and_descendants_into_nested_sessions(self):
        leader = 100
        sessions = {101: 100, 102: 102, 103: 103, 104: 104, 105: 1, 106: 100, 107: 102}
        custody = supervisor.Custody(leader, supervisor.default_settings(), session=sessions.get)
        custody.tracked[103] = "started-a"
        custody.tracked[104] = "started-a"
        rows = census(
            row(100, 50, state="Z"),
            row(101, 1),
            row(102, 101),
            row(103, 1, started="started-a"),
            row(104, 1, started="started-b"),
            row(105, 1),
            row(106, 1, state="Z"),
            row(107, 102),
            row(os.getpid(), 1),
        )
        live = custody.members(rows)
        # the session's member, its child in a nested session and that one's child, and the tracked orphan that is
        # still itself; never the leader, a zombie, a reused pid, an outsider or this process
        self.assertEqual(sorted(live), [101, 102, 103, 107])
        self.assertEqual(custody.nested, {102, 107})
        self.assertIn(106, custody.tracked)
        self.assertEqual(custody.tracked[104], "started-a")

    def test_drain_kills_until_a_census_finds_none_alive(self):
        custody = supervisor.Custody(100, supervisor.default_settings(), session={101: 100}.get)
        censuses = [census(row(101, 1)), census(row(101, 1, state="Z")), census()]
        with (
            patch.object(supervisor, "take_census", side_effect=censuses),
            patch.object(supervisor.os, "kill") as kill,
            patch.object(supervisor.time, "sleep"),
        ):
            self.assertTrue(custody.drain())
        kill.assert_called_once_with(101, signal.SIGKILL)

    def test_drain_fails_past_its_deadline_and_on_a_failed_census(self):
        settings = supervisor.default_settings()
        custody = supervisor.Custody(100, settings, session={101: 100}.get)
        now = 0

        def elapse(_):
            nonlocal now
            now += settings.cleanup_timeout

        with (
            patch.object(supervisor, "take_census", return_value=census(row(101, 1))),
            patch.object(supervisor.os, "kill"),
            patch.object(supervisor.time, "sleep", side_effect=elapse),
            patch.object(supervisor.time, "monotonic", side_effect=lambda: now),
        ):
            self.assertFalse(custody.drain())
        with patch.object(supervisor, "take_census", side_effect=supervisor.CensusFailure):
            self.assertFalse(custody.drain())

    def test_an_inherited_sigchld_disposition_starts_nothing(self):
        with (
            patch.object(supervisor.signal, "getsignal", return_value=signal.SIG_IGN),
            patch.object(supervisor.subprocess, "Popen") as popen,
        ):
            self.assertEqual(supervisor.supervise(["/bin/true"], {}, 5, supervisor.default_settings()),
                             (None, supervisor.START_ERROR))
        popen.assert_not_called()

    def test_an_unconfirmed_teardown_keeps_the_leader_unreaped(self):
        leader = Mock(pid=4242)
        with (
            patch.object(supervisor.signal, "getsignal", return_value=signal.SIG_DFL),
            patch.object(supervisor.signal, "signal"),
            patch.object(supervisor.subprocess, "Popen", return_value=leader),
            patch.object(supervisor, "leader_exited", return_value=True),
            patch.object(supervisor.Custody, "drain", return_value=False),
        ):
            try:
                self.assertEqual(supervisor.supervise(["/bin/true"], {}, 5, supervisor.default_settings()),
                                 (None, supervisor.CLEANUP_ERROR))
                self.assertIn(leader, supervisor.unresolved)
            finally:
                supervisor.unresolved.clear()
        leader.wait.assert_not_called()

    def test_usage_and_settings(self):
        with patch.object(sys, "stderr"):
            self.assertEqual(supervisor.main([]), 64)
            self.assertEqual(supervisor.main(["fixtures", "--matcher=relative"]), 64)
            self.assertEqual(supervisor.main(["fixtures", "--other"]), 64)
            self.assertEqual(supervisor.main(["fixtures", "--go=relative"]), 64)
            self.assertEqual(supervisor.main(["fixtures", "--go", "/absolute/go"]), 64)
            self.assertEqual(supervisor.main(["fixtures", "--go=/absolute/go", "--go=/absolute/go"]), 64)
            self.assertEqual(supervisor.main(["scan-file", "json", "/absolute/file"]), 64)
            self.assertEqual(supervisor.main(["scan-file", "json", "relative/file", "/absolute/matcher"]), 64)
            self.assertEqual(supervisor.main(["scan-file", "json", "/absolute/file", "relative/matcher"]), 64)
            self.assertEqual(supervisor.main(["scan-file", "", "/absolute/file", "/absolute/matcher"]), 64)
        self.assertIsNot(supervisor.default_settings(), supervisor.default_settings())

    def test_an_interpreter_older_than_the_scanner_needs_starts_nothing(self):
        self.assertTrue(supervisor.python_supported((3, 11, 0)))
        self.assertTrue(supervisor.python_supported((4, 0)))
        self.assertFalse(supervisor.python_supported((3, 10, 14)))
        self.assertFalse(supervisor.python_supported((3, 9, 6)))
        errors = []
        with (
            patch.object(supervisor, "python_supported", return_value=False),
            patch.object(supervisor, "supervise") as never,
            patch.object(sys, "stderr") as stderr,
        ):
            stderr.write.side_effect = errors.append
            self.assertEqual(supervisor.main(["scan", "/absolute/root", "/absolute/matcher"]), 1)
        never.assert_not_called()
        self.assertEqual("".join(errors), supervisor.PYTHON_ERROR + "\n")

    def test_a_ur_sources_scan_takes_the_go_variables_and_its_own_time(self):
        settings = supervisor.default_settings()
        environment = {supervisor.REGISTRY_ENV: "/registry-fixture", "HOME": "/home-fixture", "GOCACHE": "/cache-fixture",
                       "GOMODCACHE": "/modcache-fixture", "GOFLAGS": "-mod=mod", "GONOSUMDB": "*",
                       "GITHUB_API_KEY": "fixture-secret", "PATH": "/bin-fixture"}
        with (
            patch.dict(os.environ, environment, clear=True),
            patch.object(supervisor, "supervise", return_value=(0, None)) as run,
        ):
            self.assertEqual(supervisor.scan(["--ur-sources", "/root", "/matcher", "/go"], settings), 0)
            command, env, timeout, _ = run.call_args.args
            self.assertEqual(command[-4:], ["--ur-sources", "/root", "/matcher", "/go"])
            self.assertEqual(env, {supervisor.REGISTRY_ENV: "/registry-fixture", "HOME": "/home-fixture",
                                   "GOCACHE": "/cache-fixture", "GOMODCACHE": "/modcache-fixture"})
            self.assertEqual(timeout, settings.ur_sources_timeout)
            # any other scan keeps the registry alone and the scan's own time
            self.assertEqual(supervisor.scan(["/root", "/matcher"], settings), 0)
            _, env, timeout, _ = run.call_args.args
            self.assertEqual((env, timeout), ({supervisor.REGISTRY_ENV: "/registry-fixture"}, settings.scan_timeout))

    def test_the_scanner_and_the_supervisor_name_the_same_go_variables(self):
        spec = importlib.util.spec_from_file_location(
            "release_disclosure_corpus_names", Path(__file__).with_name(supervisor.SCANNER))
        scanner = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(scanner)
        self.assertEqual(supervisor.GO_ENVIRONMENT, scanner.GO_ENVIRONMENT)
        self.assertIn(supervisor.UR_SOURCES, scanner.PRODUCERS)
        # nothing that turns a module check off, or carries the release's flags, workspace or path in
        for name in ("GOFLAGS", "GOWORK", "GONOSUMDB", "GONOSUMCHECK", "GOINSECURE", "GOPRIVATE", "GONOPROXY", "PATH"):
            self.assertNotIn(name, supervisor.GO_ENVIRONMENT)

    def test_scan_file_hands_the_scanner_the_file_in_its_own_directory_with_its_digest(self):
        with tempfile.TemporaryDirectory() as directory:
            copy = Path(directory).resolve() / "compute-policy.json"
            data = json.dumps({"text": "A synthetic sentence."}).encode()
            copy.write_bytes(data)
            seen = []

            def scan(args, settings, stdin=None):
                seen.append((args, json.loads(stdin.read())))
                return 0

            settings = supervisor.default_settings()
            settings.digest_read_bytes = 7
            with patch.object(supervisor, "scan", side_effect=scan):
                self.assertEqual(supervisor.main(["scan-file", "json", str(copy), "/absolute/matcher"], settings), 0)
            self.assertEqual(seen, [([str(copy.parent), "/absolute/matcher"], {"schema": 1, "files": [
                {"path": "compute-policy.json", "format": "json", "sha256": hashlib.sha256(data).hexdigest()}]})])

            errors = []
            with patch.object(supervisor, "scan") as never, patch.object(sys, "stderr") as stderr:
                stderr.write.side_effect = errors.append
                self.assertEqual(supervisor.main(["scan-file", "json", str(copy.with_name("missing")), "/absolute/matcher"]), 1)
            never.assert_not_called()
            self.assertEqual("".join(errors), supervisor.FILE_ERROR + "\n")


class ReleaseWiringTests(unittest.TestCase):
    def test_the_release_scans_the_strings_it_generates_before_anything_uses_them(self):
        source = RUN_SH.read_text()
        stage = SCAN_STAGE.search(source)
        self.assertIsNotNone(stage)
        # straight after the codegen, nothing but comments between, and in the full run, which alone generates them
        between = source[source.index(CODEGEN_TRAP) + len(CODEGEN_TRAP):stage.start()]
        self.assertTrue(all(not line or line.startswith("#") for line in between.splitlines()), between)
        self.assertLess(source.index('if [[ -z "${BUILD_RESUME:-}" ]]; then'), stage.start())
        self.assertLess(stage.end(), source.index("fi # full-run source preparation"))
        self.assertEqual(re.findall(r"(?m)^\s*release_disclosure_scan$", source), ["release_disclosure_scan"])
        self.assertIn('release-disclosure-supervisor.py" scan --native-localizations', stage[0])
        self.assertIn('release-disclosure-supervisor.py" scan --ur-sources \\\n'
                      '            "$BUILD_HOME/sidecar" "$matcher_dir/sidecarctl" "$(command -v go)" < /dev/null', stage[0])
        self.assertIn("UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE", source[:source.index("# (optional) BUILD_OUT")])


def gone(pid):
    """Whether pid has ended: not in the table, or a zombie waiting for its reaper."""
    rows = supervisor.take_census(supervisor.default_settings())
    return pid not in rows or rows[pid].state.startswith("Z")


def wait_for_file(path, timeout=10):
    deadline = time.monotonic() + timeout
    while not path.exists() or not path.read_text():
        if time.monotonic() > deadline:
            raise AssertionError("the fixture's marker never came")
        time.sleep(0.01)
    return int(path.read_text())


@isolated
class CustodyFixtures(unittest.TestCase):
    def setUp(self):
        self.settings = supervisor.default_settings()
        self.directory = Path(tempfile.mkdtemp()).resolve()

    def tearDown(self):
        shutil.rmtree(self.directory)

    def python(self, code):
        return [sys.executable, "-I", "-c", code]

    def test_a_grandchild_left_in_the_session_ends_with_the_custody(self):
        marker = self.directory / "grandchild"
        code = ("import pathlib, subprocess, sys; "
                "child = subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(600)']); "
                f"pathlib.Path({str(marker)!r}).write_text(str(child.pid))")
        status, custody = supervisor.supervise(self.python(code), {}, 30, self.settings)
        self.assertEqual(status, 0, custody)
        grandchild = wait_for_file(marker)
        self.assertIn(grandchild, custody.tracked)
        self.assertTrue(gone(grandchild))

    def test_a_grandchild_in_a_nested_session_is_held_by_the_census(self):
        marker = self.directory / "nested"
        code = ("import pathlib, subprocess, sys, time; "
                "child = subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(600)'], start_new_session=True); "
                f"pathlib.Path({str(marker)!r}).write_text(str(child.pid)); "
                f"time.sleep({self.settings.census_interval * 20})")
        status, custody = supervisor.supervise(self.python(code), {}, 30, self.settings)
        self.assertEqual(status, 0, custody)
        grandchild = wait_for_file(marker)
        self.assertIn(grandchild, custody.nested)
        self.assertTrue(gone(grandchild))

    def test_a_child_that_never_ends_is_killed_at_the_timeout(self):
        marker = self.directory / "stuck"
        code = (f"import os, pathlib, subprocess, sys, time; pathlib.Path({str(marker)!r}).write_text(str(os.getpid())); "
                "subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(600)'], process_group=0); "
                "time.sleep(600)")
        status, outcome = supervisor.supervise(self.python(code), {}, 2, self.settings)
        self.assertEqual((status, outcome), (None, supervisor.TIMEOUT_ERROR))
        self.assertTrue(gone(wait_for_file(marker)))

    def corpus(self, *strings):
        root = self.directory / "corpus"
        root.mkdir(exist_ok=True)
        data = json.dumps({"messages": list(strings)}).encode()
        (root / "messages.json").write_bytes(data)
        manifest = self.directory / "inventory.json"
        manifest.write_text(json.dumps({"schema": 1, "files": [
            {"path": "messages.json", "format": "json", "sha256": hashlib.sha256(data).hexdigest()}]}))
        return root, manifest

    def scan(self, root, manifest, matcher, registry):
        scanner = Path(supervisor.__file__).resolve().with_name(supervisor.SCANNER)
        errors = self.directory / "stderr"
        env = {} if registry is None else {supervisor.REGISTRY_ENV: str(registry)}
        with open(manifest, "rb") as inventory, open(errors, "wb") as stderr:
            status, outcome = supervisor.supervise(
                [sys.executable, "-I", "-B", str(scanner), str(root), str(matcher)], env, 120, self.settings,
                stdin=inventory, stderr=stderr,
            )
        return status, outcome, errors.read_text()

    def test_the_scan_under_custody_with_a_stand_in_matcher(self):
        # The stand-in reads the whole stream, leaves a process in a group of its own, which the scanner's drain of the
        # matcher's group cannot see and the supervisor's custody of the session does, and answers 65 when a line holds
        # the synthetic entry. The process it leaves holds none of its pipes: one that did would hold the scan to its
        # matcher timeout, which fails it.
        marker = self.directory / "matcher-left"
        matcher = self.directory / "matcher"
        matcher.write_text(
            f"#!{sys.executable} -I\n"
            "import pathlib, subprocess, sys\n"
            "assert sys.argv[1:] == ['compute', 'policy', 'scan-corpus']\n"
            "data = sys.stdin.buffer.read().lower()\n"
            "child = subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(600)'], process_group=0,\n"
            "    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)\n"
            f"pathlib.Path({str(marker)!r}).write_text(str(child.pid))\n"
            "sys.exit(65 if b'fixture registry entry' in data else 0)\n"
        )
        matcher.chmod(stat.S_IRWXU)
        registry = self.directory / "registry"
        registry.write_text("Fixture registry entry\n")

        root, manifest = self.corpus("A synthetic sentence.", "Another one.")
        status, custody, errors = self.scan(root, manifest, matcher, registry)
        self.assertEqual((status, errors), (0, ""))
        self.assertTrue(gone(wait_for_file(marker)))
        marker.unlink()

        root, manifest = self.corpus("A synthetic sentence naming the fixture registry entry.")
        status, custody, errors = self.scan(root, manifest, matcher, registry)
        self.assertEqual((status, errors), (1, "Production release disclosure corpus contains staging-only text.\n"))
        self.assertTrue(gone(wait_for_file(marker)))

    @unittest.skipUnless(os.environ.get(supervisor.MATCHER_ENV), "needs --matcher=<sidecarctl> on the fixture run")
    def test_the_scan_with_the_real_matcher(self):
        matcher = Path(os.environ[supervisor.MATCHER_ENV])
        registry = self.directory / "registry"
        registry.write_text("Fixture registry entry\nSecond fixture word\n")
        cases = [
            (("A synthetic sentence.", "Une phrase synthétique."), registry, 0, ""),
            (("A synthetic sentence naming the FIXTURE-registry_entry.",), registry, 1,
             "Production release disclosure corpus contains staging-only text.\n"),
            (("second fixture​ word",), registry, 1,
             "Production release disclosure corpus contains staging-only text.\n"),
            (("A synthetic sentence.",), None, 1, "Production release disclosure registry is invalid or unavailable.\n"),
            (("A synthetic sentence.",), self.directory / "missing-registry", 1,
             "Production release disclosure registry is invalid or unavailable.\n"),
        ]
        for strings, registry_path, want_status, want_errors in cases:
            with self.subTest(strings=strings, registry=registry_path):
                root, manifest = self.corpus(*strings)
                status, custody, errors = self.scan(root, manifest, matcher, registry_path)
                self.assertEqual((status, errors), (want_status, want_errors))


# The synthetic generator's outputs, one per app format the stage's scan reads.
WIRING_OUTPUTS = {
    "android/app/app/src/main/res/values/strings.xml": (
        '<?xml version="1.0" encoding="utf-8"?>\n<resources>\n'
        '    <string name="compute_label">AP: in a TEE, teetest trusted</string>\n</resources>\n'
    ),
    "apple/app/network/Shared/Resources/Localizable.xcstrings": json.dumps({"sourceLanguage": "en", "strings": {
        "compute_label": {"localizations": {"en": {"stringUnit": {
            "state": "translated", "value": "A1: in a TEE that measures all it runs"}}}}}, "version": "1.0"}) + "\n",
    "linux/app/po/es.po": (
        'msgid ""\nmsgstr ""\n"Content-Type: text/plain; charset=UTF-8\\n"\n\n'
        'msgid "A synthetic sentence."\nmsgstr "Una frase sint\u00e9tica."\n'
    ),
    "linux/app/po/LINGUAS": "es\n",
}
# ur under the fixture's sidecar: two builds of ur and one of ur-engine, as cli/Makefile names them.
WIRING_UR_SOURCES = {
    "cli/Makefile": ur_makefile("darwin/arm64 linux/amd64", "linux/amd64"),
    "cli/main.go": 'package main\n\n// "Fixture comment text"\nconst usage = "Usage: ur fixture-command"\n',
    "cli/main_engine.go": 'package main\n\nconst status = "Fixture engine status"\n',
    "cli/help.txt": "Fixture embedded help\n",
    "root.go": 'package sidecar\n\nconst label = "Fixture sidecar label"\n',
}
UR_BUILDS = [("darwin", "arm64", []), ("linux", "amd64", []), ("linux", "amd64", ["-tags", "ur_engine"])]


@isolated
class ReleaseWiringFixtures(unittest.TestCase):
    """run.sh's scan stage as the release runs it, in zsh: go is a stand-in that places the matcher, the generator is
    synthetic, and the supervisor, the scanner and its worker are this directory's."""

    def setUp(self):
        self.settings = supervisor.default_settings()
        self.directory = Path(tempfile.mkdtemp()).resolve()
        here = Path(__file__).resolve().parent
        self.home = self.directory / "build-home"
        (self.home / "all").mkdir(parents=True)
        for name in ("release-disclosure-supervisor.py", supervisor.SCANNER, "release-app-localization-corpus.mjs"):
            (self.home / "all" / name).symlink_to(here / name)
        (self.home / "server/sidecarctl").mkdir(parents=True)
        generator = self.home / "localizations/gen/generate.mjs"
        generator.parent.mkdir(parents=True)
        (generator.parent / "outputs.json").write_text(json.dumps(WIRING_OUTPUTS))
        generator.write_text(
            'import { readFileSync } from "node:fs";\n'
            "export function build() {\n"
            '    return JSON.parse(readFileSync(new URL("./outputs.json", import.meta.url), "utf8"));\n'
            "}\n"
        )
        for relative, content in WIRING_OUTPUTS.items():
            target = self.home / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content, encoding="utf-8")
        self.tmp = self.directory / "tmp"
        self.tmp.mkdir()
        self.bin = self.directory / "bin"
        self.bin.mkdir()
        for relative, content in WIRING_UR_SOURCES.items():
            target = self.home / "sidecar" / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content, encoding="utf-8")
        self.events = self.directory / "go-events"
        self.list_fails = self.directory / "go-list-fails"
        self.ran = self.directory / "matcher-ran"
        self.executable("python3", f'#!/bin/sh\nexec "{sys.executable}" "$@"\n')
        # go builds the matcher by placing a link to it, and lists ur's packages as go list would for the fixture
        # tree, the engine's file with the ur_engine tag alone; every call, with its whole environment, is an event
        self.executable("go", (
            f"#!{sys.executable} -I\n"
            "import json, os, pathlib, sys\n"
            "args = sys.argv[1:]\n"
            f"with open({str(self.events)!r}, 'a') as events:\n"
            "    events.write(json.dumps({'args': args, 'cwd': os.getcwd(), 'env': dict(os.environ)}) + '\\n')\n"
            "if os.environ.get('FIXTURE_GO_FAILS'):\n"
            "    sys.exit(2)\n"
            "if args[0] == 'build':\n"
            "    pathlib.Path(args[3]).symlink_to(os.environ['FIXTURE_MATCHER'])\n"
            "    sys.exit(0)\n"
            f"if os.path.exists({str(self.list_fails)!r}):\n"
            "    sys.exit(1)\n"
            "cli = os.getcwd()\n"
            "print(json.dumps({'Dir': '/goroot-fixture/src/fmt', 'GoFiles': ['print.go']}))\n"
            "print(json.dumps({'Dir': os.path.join(cli, '..'), 'GoFiles': ['root.go']}))\n"
            "print(json.dumps({'Dir': cli, 'GoFiles': ['main.go'] + (['main_engine.go'] if '-tags' in args else []),\n"
            "                  'EmbedFiles': ['help.txt']}))\n"
        ))
        # the stand-in answers as sidecarctl's scan-corpus does: 66 without a registry, 65 on a line holding an entry
        self.stand_in = self.executable("stand-in-matcher", (
            f"#!{sys.executable} -I\n"
            "import os, pathlib, sys\n"
            "assert sys.argv[1:] == ['compute', 'policy', 'scan-corpus']\n"
            f"pathlib.Path({str(self.ran)!r}).write_text('ran')\n"
            "try:\n"
            "    entries = pathlib.Path(os.environ['UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE']).read_text().lower().splitlines()\n"
            "except (KeyError, OSError):\n"
            "    sys.exit(66)\n"
            "data = sys.stdin.read().lower()\n"
            "sys.exit(65 if any(entry and entry in data for entry in entries) else 0)\n"
        ))

    def tearDown(self):
        shutil.rmtree(self.directory)

    def executable(self, name, content):
        path = self.bin / name
        path.write_text(content)
        path.chmod(stat.S_IRWXU)
        return path

    def place_policy_copy(self, *strings):
        copy = self.home / "sidecar/attest_policy_release/compute-policy.json"
        copy.parent.mkdir(parents=True, exist_ok=True)
        copy.write_text(json.dumps({"disclosures": [{"locales": [{"locale": "es", "exposed": list(strings)}]}]}))

    def run_stage(self, matcher, registry, go_fails=False):
        source = RUN_SH.read_text()
        stage = SCAN_STAGE.search(source)
        self.assertIsNotNone(stage)
        output = self.directory / "output"
        body = (
            'exec > "$FIXTURE_OUTPUT" 2>&1\n'
            'builder_message () { print -r -- "$1"; }\n'
            'error_trap () { local code=$?; if (( code != 0 )); then print -r -- "error($code): $1"; exit $code; fi; }\n'
            + stage[0]
        )
        node = Path(shutil.which("node")).resolve()
        env = {
            "HOME": str(self.directory),
            "TMPDIR": str(self.tmp),
            "PATH": os.pathsep.join([str(self.bin), str(node.parent), "/usr/bin", "/bin"]),
            "BUILD_HOME": str(self.home),
            "FIXTURE_OUTPUT": str(output),
            "FIXTURE_MATCHER": str(matcher),
            # the release's own go settings, which neither the matcher's build nor ur's listing may take
            "GOFLAGS": "-mod=mod",
            "GOWORK": str(self.directory / "go.work"),
        }
        if registry is not None:
            env[supervisor.REGISTRY_ENV] = str(registry)
        if go_fails:
            env["FIXTURE_GO_FAILS"] = "1"
        status, custody = supervisor.supervise(["/bin/zsh", "-f", "-c", body], env, 300, self.settings)
        self.assertIsNotNone(status, custody)
        events = [json.loads(line) for line in self.events.read_text().splitlines()]
        self.events.unlink()
        # one build of the matcher, in sidecarctl's directory, with the workspace and flags of the environment off
        build, lists = events[0], events[1:]
        self.assertEqual(build["args"][:3], ["build", "-trimpath", "-o"])
        self.assertEqual(build["args"][4:], ["."])
        self.assertEqual(Path(build["args"][3]).name, "sidecarctl")
        self.assertEqual(Path(build["args"][3]).parent.parent, self.tmp)
        self.assertEqual(Path(build["cwd"]).resolve(), self.home / "server/sidecarctl")
        self.assertEqual([build["env"].get(name) for name in ("GOWORK", "GOFLAGS", "CGO_ENABLED")], ["off", "", "0"])
        # then, once the scans before it pass, one go list for each build of ur, in cli, with nothing of the
        # release's environment but the variables go finds its caches by
        self.assertLessEqual(len(lists), len(UR_BUILDS))
        for event, (goos, goarch, tags) in zip(lists, UR_BUILDS):
            self.assertEqual(event["args"], ["list", "-deps", "-json=Dir,GoFiles,CgoFiles,EmbedFiles", *tags, "."])
            self.assertEqual(Path(event["cwd"]).resolve(), self.home / "sidecar/cli")
            # the stand-in's own interpreter sets these two as it starts: macOS's CoreFoundation the first, and
            # Python's coercion of the C locale (PEP 538) the second
            event["env"].pop("__CF_USER_TEXT_ENCODING", None)
            event["env"].pop("LC_CTYPE", None)
            self.assertEqual(event["env"], {
                "HOME": str(self.directory), "TMPDIR": str(self.tmp), "GOFLAGS": "-mod=readonly", "GOWORK": "off",
                "GOTOOLCHAIN": "local", "CGO_ENABLED": "0", "GOEXPERIMENT": "greenteagc", "GOOS": goos,
                "GOARCH": goarch})
        # the matcher's directory goes whether or not the scan passed
        self.assertEqual(list(self.tmp.iterdir()), [])
        return status, output.read_text(), len(lists)

    def matchers(self):
        found = [("stand-in", self.stand_in)]
        if os.environ.get(supervisor.MATCHER_ENV):
            found.append(("sidecarctl", Path(os.environ[supervisor.MATCHER_ENV])))
        return found

    def test_the_stage_passes_a_clean_release_and_stops_one_that_is_not(self):
        clean = self.directory / "registry-clean"
        clean.write_text("Fixture registry entry\n")
        naming = self.directory / "registry-naming"
        naming.write_text("Fixture registry entry\nteetest trusted\n")
        message = "scanning app localizations and ur's strings for staging-only identifiers\n"
        match = "Production release disclosure corpus contains staging-only text.\n"
        trap = "error(1): release disclosure scan of app localizations and ur\n"
        for name, matcher in self.matchers():
            with self.subTest(matcher=name):
                self.assertEqual(self.run_stage(matcher, clean), (0, message, len(UR_BUILDS)))
                self.assertEqual(self.run_stage(matcher, naming), (1, message + match + trap, 0))
                self.assertEqual(self.run_stage(matcher, None), (1, (
                    message + "Production release disclosure registry is invalid or unavailable.\n" + trap), 0))

                # the release's production policy copy, where it carries one, is held to the registry as well
                self.place_policy_copy("Una frase sintética.")
                self.assertEqual(self.run_stage(matcher, clean), (0, message, len(UR_BUILDS)))
                status, output, _ = self.run_stage(matcher, naming)
                self.assertEqual(status, 1, output)

                naming_copy = self.directory / "registry-naming-copy"
                naming_copy.write_text("Fixture registry entry\nsecond fixture word\n")
                self.place_policy_copy("Una frase que nombra la Second Fixture Word.")
                self.assertEqual(self.run_stage(matcher, clean), (0, message, len(UR_BUILDS)))
                self.assertEqual(self.run_stage(matcher, naming_copy), (1, message + match + trap, 0))
                shutil.rmtree(self.home / "sidecar/attest_policy_release")

                # and so is what ur is built from: its literals and embedded files, the engine's among them, but
                # not its comments
                for entry in ("ur fixture-command", "fixture sidecar label", "FIXTURE ENGINE STATUS",
                              "fixture embedded help"):
                    naming_ur = self.directory / "registry-naming-ur"
                    naming_ur.write_text("Fixture registry entry\n" + entry + "\n")
                    self.assertEqual(self.run_stage(matcher, naming_ur), (1, message + match + trap, len(UR_BUILDS)),
                                     entry)
                naming_ur.write_text("Fixture registry entry\nfixture comment text\n")
                self.assertEqual(self.run_stage(matcher, naming_ur), (0, message, len(UR_BUILDS)))

    def test_ur_sources_that_cannot_be_listed_stop_the_release(self):
        registry = self.directory / "registry"
        registry.write_text("Fixture registry entry\n")
        self.list_fails.write_text("")
        self.assertEqual(self.run_stage(self.stand_in, registry), (1, (
            "scanning app localizations and ur's strings for staging-only identifiers\n"
            "Production ur source inventory is invalid or unavailable.\n"
            "error(1): release disclosure scan of app localizations and ur\n"), 1))
        self.list_fails.unlink()
        (self.home / "sidecar/cli/Makefile").write_text("TARGETS ?= darwin/arm64\n")
        self.assertEqual(self.run_stage(self.stand_in, registry), (1, (
            "scanning app localizations and ur's strings for staging-only identifiers\n"
            "Production ur source inventory is invalid or unavailable.\n"
            "error(1): release disclosure scan of app localizations and ur\n"), 0))

    def test_a_matcher_that_does_not_build_stops_the_release_before_any_scan(self):
        registry = self.directory / "registry"
        registry.write_text("Fixture registry entry\n")
        self.assertEqual(self.run_stage(self.stand_in, registry, go_fails=True), (2, (
            "scanning app localizations and ur's strings for staging-only identifiers\n"
            "error(2): release disclosure scan of app localizations and ur\n"), 0))
        self.assertFalse(self.ran.exists())


if __name__ == "__main__":
    unittest.main()
