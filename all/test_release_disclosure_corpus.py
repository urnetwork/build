"""Neutral fixtures for the release disclosure corpus and its private children.

The fixtures that start real processes run only under `release-disclosure-supervisor.py fixtures`, which holds every
process they start and confirms that none outlives the run; anywhere else unittest skips them.
"""

import contextlib
import hashlib
import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch


spec = importlib.util.spec_from_file_location(
    "release_disclosure_corpus", Path(__file__).with_name("release-disclosure-corpus.py")
)
corpus = importlib.util.module_from_spec(spec)
spec.loader.exec_module(corpus)


def file_entry(path, data, format_name):
    return {"path": path, "format": format_name, "sha256": hashlib.sha256(data).hexdigest()}


def inventory(*entries):
    return json.dumps({"schema": 1, "files": entries}).encode()


def records(wire):
    return [json.loads(line) for line in wire.splitlines()]


def wire_from_root(root, entries, settings=None):
    descriptor = corpus.open_corpus_root(root)
    try:
        return corpus.corpus_wire(descriptor, entries, settings or corpus.default_settings())
    finally:
        os.close(descriptor)


def main_with_manifest(args, content, settings=None):
    with tempfile.TemporaryFile() as manifest:
        manifest.write(content)
        manifest.seek(0)
        return corpus.main(args, manifest, settings)


def settings_with(**fields):
    settings = corpus.default_settings()
    for name, value in fields.items():
        setattr(settings, name, value)
    return settings


# Set only by release-disclosure-supervisor.py's fixture run, which holds the processes these fixtures start.
FIXTURES_ENV = "UR_RELEASE_DISCLOSURE_FIXTURES"
isolated = unittest.skipUnless(
    os.environ.get(FIXTURES_ENV) == "isolated", "starts real processes: run it with release-disclosure-supervisor.py fixtures"
)


class CorpusTests(unittest.TestCase):
    def test_each_release_representation_is_decoded(self):
        cases = [
            ("json", br'{"Example\u0020Name":"approved","Example\u0020Name":["draft\u002didentity"]}',
             ["Example Name", "approved", "Example Name", "draft-identity"]),
            ("xml", b'<resources><string name="label">Example &#x4e;<i>am</i>e</string></resources>',
             ["label", "Example Name"]),
            ("apple-strings", br'/* Translator Example */ "label" = "Example\u0020Name";',
             ["/* Translator Example */", "label", "Example Name"]),
            ("gettext", b'#. Translator Example\nmsgid "label"\nmsgstr ""\n"Example "\n"Name"\n',
             ["#. Translator Example", "label", "Example Name"]),
            ("text", b"Example Name\nOther", ["Example Name", "Other"]),
        ]
        for format_name, data, expected in cases:
            with self.subTest(format=format_name):
                values = list(corpus.decoded_strings(data, format_name))
                self.assertTrue(all(value in values for value in expected))
        self.assertEqual(list(corpus.decoded_strings(cases[0][1], "json")), cases[0][2])

    def test_android_inverts_the_generator_escapes_and_windows_preserves_literal_text(self):
        escaped = r"""  Example\'s \"Name\" \\ &amp; &lt; &gt;\n\t tail  """
        plurals = r"""<plurals name="sample"><item quantity="one">One\'s</item></plurals>"""
        android = (
            '<resources><string name="label">"' + escaped + '"</string>'
            + plurals + '<string name="spaces"> Example \r\n Name </string></resources>'
        )
        expected = '  Example\'s "Name" \\ & < >\n\t tail  '
        strings = list(corpus.decoded_strings(android.encode(), "android-xml"))
        self.assertEqual(strings, ["label", expected, "sample", "one", "One's", "spaces", "Example Name"])

        resw = '<root><data name="label"><value>' + escaped + '</value></data></root>'
        windows = list(corpus.decoded_strings(resw.encode(), "xml"))
        self.assertIn(r"""  Example\'s \"Name\" \\ & < >\n\t tail  """, windows)
        self.assertNotIn(expected, windows)

    def test_android_refuses_unsupported_escape_and_xml_refuses_a_dtd(self):
        for data, format_name in [
            (br'<resources><string>Example\q</string></resources>', "android-xml"),
            (b'<resources><string>"Example</string></resources>', "android-xml"),
            (b'<!DOCTYPE r [<!ENTITY e "Example">]><r>&e;</r>', "xml"),
        ]:
            with self.subTest(data=data), self.assertRaises(corpus.InvalidCorpus):
                list(corpus.decoded_strings(data, format_name))

    def test_inventory_rejects_empty_duplicate_and_escaping_entries(self):
        item = file_entry("locales/messages.json", b"{}", "json")
        cases = [
            inventory(),
            inventory(item, item),
            inventory(dict(item, path="../outside")),
            inventory(dict(item, path="/outside")),
            inventory(dict(item, path="locales/./messages.json")),
            inventory(dict(item, path="locales\\messages.json")),
            inventory(dict(item, format="opaque-package")),
            inventory(dict(item, sha256="short")),
            b'{"schema":1,"schema":1,"files":[]}',
        ]
        for manifest in cases:
            with self.subTest(manifest=manifest), self.assertRaises(corpus.InvalidCorpus):
                corpus.read_inventory(manifest, corpus.default_settings())

    def test_inventory_enforces_byte_and_entry_limits(self):
        manifest = inventory(file_entry("one", b"a", "text"), file_entry("two", b"b", "text"))
        settings = settings_with(max_manifest_bytes=len(manifest))
        self.assertEqual(len(corpus.read_inventory(manifest, settings)), 2)
        with self.assertRaises(corpus.InvalidCorpus):
            corpus.read_inventory(manifest + b" ", settings)
        with self.assertRaises(corpus.InvalidCorpus):
            corpus.read_inventory(manifest, settings_with(max_files=1))
        # each call's settings are its own
        self.assertIsNot(corpus.default_settings(), corpus.default_settings())

    def test_manifest_pipe_accepts_exact_limit_only_after_eof(self):
        content = inventory(file_entry("example", b"Example", "text"))
        read, write = os.pipe()
        with os.fdopen(read, "rb") as source, os.fdopen(write, "wb") as producer:
            producer.write(content)
            producer.close()
            self.assertEqual(corpus.read_manifest_input(source, settings_with(max_manifest_bytes=len(content))), content)
            self.assertTrue(os.get_blocking(source.fileno()))

    def test_manifest_pipe_deadline_covers_empty_partial_and_complete_input(self):
        args = [str(Path(__file__).resolve().parent), str(Path(__file__).resolve())]
        manifest = inventory(file_entry("example", b"Example", "text"))
        for content in (b"", manifest[:10], manifest):
            read, write = os.pipe()
            with self.subTest(content=content), os.fdopen(read, "rb") as source, os.fdopen(write, "wb") as producer:
                producer.write(content)
                producer.flush()
                output = io.StringIO()
                with patch.object(corpus, "run_matcher") as matcher:
                    with contextlib.redirect_stderr(output):
                        self.assertEqual(corpus.main(args, source, settings_with(manifest_timeout=0.025)), 1)
                    matcher.assert_not_called()
                self.assertEqual(output.getvalue(), corpus.CORPUS_ERROR + "\n")
                self.assertTrue(os.get_blocking(source.fileno()))

    def test_manifest_pipe_refuses_oversize_without_waiting_for_eof(self):
        read, write = os.pipe()
        with os.fdopen(read, "rb") as source, os.fdopen(write, "wb") as producer:
            producer.write(b"Example")
            producer.flush()
            settings = settings_with(max_manifest_bytes=4, manifest_timeout=0.1)
            with patch.object(corpus, "remaining", wraps=corpus.remaining) as timer:
                with self.assertRaises(corpus.InvalidCorpus):
                    corpus.read_manifest_input(source, settings)
                timer.assert_called_once()

    def test_manifest_wait_honors_an_interrupt(self):
        def interrupted_poll(_timeout):
            corpus.interrupt(None, None)
            return []

        read, write = os.pipe()
        with os.fdopen(read, "rb") as source, os.fdopen(write, "wb"):
            with patch.object(corpus, "interrupted", False), patch.object(
                corpus.selectors.PollSelector, "select", side_effect=interrupted_poll
            ) as poll:
                with self.assertRaises(corpus.InvalidCorpus):
                    corpus.read_manifest_input(source, corpus.default_settings())
                poll.assert_called_once()
            self.assertTrue(os.get_blocking(source.fileno()))

    def test_records_require_exact_regular_inventory_bytes(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            data = br'{"label":"Example\u0020Name"}'
            (root / "locales").mkdir()
            document = root / "locales/messages.json"
            document.write_bytes(data)
            item = file_entry("locales/messages.json", data, "json")
            self.assertEqual(records(wire_from_root(root, [item])), ["locales/messages.json", "label", "Example Name"])
            document.write_bytes(b"{}")
            with self.assertRaises(corpus.InvalidCorpus):
                wire_from_root(root, [item])
            (root / "alias").symlink_to(root / "locales", target_is_directory=True)
            (root / "messages.json").symlink_to(document)
            os.mkfifo(root / "pipe")
            root_fd = os.open(root, corpus.DIRECTORY_FLAGS)
            try:
                limit = corpus.default_settings().max_file_bytes
                for path in ("alias/messages.json", "messages.json"):
                    with self.assertRaises(OSError):
                        corpus.read_corpus_file(root_fd, path, limit)
                with self.assertRaises(corpus.InvalidCorpus):
                    corpus.read_corpus_file(root_fd, "pipe", limit)
            finally:
                os.close(root_fd)

    def test_root_handle_remains_pinned_when_its_path_is_replaced(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve() / "corpus"
            root.mkdir()
            first = file_entry("a", b"Example", "text")
            second = file_entry("b", b"Sample", "text")
            (root / "a").write_bytes(b"Example")
            (root / "b").write_bytes(b"Sample")
            read_file = corpus.read_corpus_file

            def swap_after_first(root_fd, path, limit):
                data = read_file(root_fd, path, limit)
                if path == "a":
                    root.rename(root.with_name("original"))
                    root.mkdir()
                    (root / "b").write_bytes(b"Replacement")
                return data

            with patch.object(corpus, "read_corpus_file", side_effect=swap_after_first):
                self.assertEqual(records(wire_from_root(root, [first, second])), ["a", "Example", "b", "Sample"])

    def test_root_replacement_after_admission_refuses_even_identical_bytes(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve() / "corpus"
            root.mkdir()
            path, data = "example", b"Example"
            (root / path).write_bytes(data)
            manifest = inventory(file_entry(path, data, "text"))
            args = [str(root), str(Path(__file__).resolve())]

            def replace_after_admission(source, _settings):
                root.rename(root.with_name("original"))
                root.mkdir()
                (root / path).write_bytes(data)
                return source.read()

            output = io.StringIO()
            with patch.object(corpus, "read_manifest_input", side_effect=replace_after_admission):
                with patch.object(corpus, "run_matcher") as matcher, contextlib.redirect_stderr(output):
                    self.assertEqual(main_with_manifest(args, manifest), 1)
                matcher.assert_not_called()
            self.assertEqual(output.getvalue(), corpus.CORPUS_ERROR + "\n")

    def test_root_admission_refuses_symlink_components(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            (root / "original/child").mkdir(parents=True)
            (root / "alias").symlink_to(root / "original", target_is_directory=True)
            for path in (root / "alias", root / "alias/child"):
                with self.subTest(path=path), self.assertRaises(OSError):
                    corpus.open_corpus_root(path)

    def test_raw_decoded_and_wire_limits_refuse_before_matching(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            data = b'a'
            (root / "first").write_bytes(data)
            (root / "second").write_bytes(data)
            entries = [file_entry(path, data, "text") for path in ("first", "second")]
            for name, limit in [
                ("max_file_bytes", 0),
                ("max_file_decoded_bytes", 5),
                ("max_corpus_bytes", 12),
                ("max_wire_bytes", 9),
            ]:
                with self.subTest(bound=name), self.assertRaises(corpus.InvalidCorpus):
                    wire_from_root(root, entries, settings_with(**{name: limit}))
            settings = settings_with(max_file_bytes=1, max_file_decoded_bytes=7)
            self.assertEqual(records(wire_from_root(root, entries, settings)), ["first", "a", "second", "a"])

    def test_status_and_parse_failures_are_fixed(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            data = b"Example Name"
            (root / "example-name.txt").write_bytes(data)
            manifest = inventory(file_entry("example-name.txt", data, "text"))
            args = [str(root), str(Path(__file__).resolve())]
            for status, expected in [
                (corpus.MATCH, "Production release disclosure corpus contains staging-only text."),
                (corpus.INVALID_REGISTRY, "Production release disclosure registry is invalid or unavailable."),
                (27, corpus.MATCHER_ERROR),
            ]:
                output = io.StringIO()
                with patch.object(corpus, "run_matcher", return_value=status), contextlib.redirect_stderr(output):
                    self.assertEqual(main_with_manifest(args, manifest), 1)
                self.assertEqual(output.getvalue(), expected + "\n")

            output = io.StringIO()
            with (
                patch.object(corpus, "run_matcher", side_effect=corpus.ChildCleanupUnresolved("Example private detail")),
                contextlib.redirect_stderr(output),
            ):
                self.assertEqual(main_with_manifest(args, manifest), 1)
            self.assertEqual(output.getvalue(), corpus.CLEANUP_ERROR + "\n")

            malformed = b'{"draft-identity":invalid}'
            (root / "example-name.json").write_bytes(malformed)
            manifest = inventory(file_entry("example-name.json", malformed, "json"))
            output = io.StringIO()
            with contextlib.redirect_stderr(output):
                self.assertEqual(main_with_manifest(args, manifest), 1)
            self.assertEqual(output.getvalue(), corpus.CORPUS_ERROR + "\n")

    def test_matcher_is_sidecarctl_scan_corpus_with_the_registry_alone(self):
        settings = corpus.default_settings()
        environment = {corpus.REGISTRY_ENV: "/registry-path-fixture", "EXAMPLE_OTHER": "Example"}
        with patch.dict(os.environ, environment), patch.object(corpus, "bounded_child", return_value=(65, b"")) as child:
            self.assertEqual(corpus.run_matcher(Path("/matcher-fixture"), b'"Example"\n', settings), 65)
        command, env, timeout, passed = child.call_args.args
        self.assertEqual(command, ["/matcher-fixture", "compute", "policy", "scan-corpus"])
        self.assertEqual(env, {corpus.REGISTRY_ENV: "/registry-path-fixture"})
        self.assertEqual((timeout, passed), (settings.matcher_timeout, settings))
        self.assertEqual(child.call_args.kwargs, {"payload": b'"Example"\n'})
        with patch.dict(os.environ, {}, clear=True), patch.object(corpus, "bounded_child", return_value=(66, b"")) as child:
            self.assertEqual(corpus.run_matcher(Path("/matcher-fixture"), b"", settings), 66)
        self.assertEqual(child.call_args.args[1], {})

    def test_children_lead_their_own_group_inside_the_scanners_session(self):
        with (
            patch.object(corpus.signal, "getsignal", return_value=corpus.signal.SIG_DFL),
            patch.object(corpus.signal, "signal"),
            patch.object(corpus.subprocess, "Popen", side_effect=OSError) as popen,
        ):
            with self.assertRaises(OSError):
                corpus.bounded_child(["/matcher-fixture"], {}, 5, corpus.default_settings())
        options = popen.call_args.kwargs
        self.assertEqual(options["process_group"], 0)
        self.assertNotIn("start_new_session", options)

    def test_stdin_and_path_resolution_errors_are_fixed(self):
        class BrokenInput:
            def fileno(self):
                raise OSError("Example private input")

        args = [str(Path(__file__).resolve().parent), str(Path(__file__).resolve())]
        output = io.StringIO()
        with contextlib.redirect_stderr(output):
            self.assertEqual(corpus.main(args, BrokenInput()), 1)
            with patch.object(Path, "resolve", side_effect=RuntimeError("Example symlink path")):
                self.assertEqual(main_with_manifest(args, b""), 1)
        self.assertEqual(output.getvalue(), (corpus.CORPUS_ERROR + "\n") * 2)


class ChildTests(unittest.TestCase):
    @isolated
    def test_child_output_limits_cover_both_streams(self):
        for descriptor in (1, 2):
            command = [sys.executable, "-c", f"import os; os.write({descriptor}, b'Example' * 16384)"]
            with self.subTest(descriptor=descriptor), self.assertRaises(corpus.ChildFailure):
                corpus.bounded_child(command, {}, 5, settings_with(max_diagnostic_bytes=32))

    @isolated
    def test_timeout_bounds_a_child_that_never_reads(self):
        command = [sys.executable, "-c", "import time; time.sleep(30)"]
        with self.assertRaises(corpus.ChildFailure):
            corpus.bounded_child(command, {}, 0.25, corpus.default_settings(), payload=b"Example" * (1024 * 1024))

    @isolated
    def test_incomplete_matcher_input_cannot_report_success(self):
        with self.assertRaises(corpus.ChildFailure):
            corpus.bounded_child([sys.executable, "-c", "pass"], {}, 5, corpus.default_settings(),
                                 payload=b"Example" * (1024 * 1024))

    def test_post_reap_deadline_and_incomplete_input_never_signal(self):
        for expired in (False, True):
            with self.subTest(expired=expired):
                now = 0
                child = Mock(pid=321, returncode=None, stdin=None, stdout=None, stderr=None)

                def reap():
                    nonlocal now
                    child.returncode = 0
                    if expired:
                        now = 5
                    return 0

                child.wait.side_effect = reap
                with (
                    patch.object(corpus.subprocess, "Popen", return_value=child),
                    patch.object(corpus, "child_pipes", return_value=(int(expired), b"")),
                    patch.object(corpus.os, "waitid", return_value=object()),
                    patch.object(corpus, "group_has_live_descendants", return_value=False),
                    patch.object(corpus.time, "monotonic", side_effect=lambda: now),
                    patch.object(corpus.os, "killpg") as signal_group,
                ):
                    with self.assertRaises(corpus.ChildFailure):
                        corpus.bounded_child([], {}, 5, corpus.default_settings(), payload=b"x")
                child.wait.assert_called_once_with()
                signal_group.assert_not_called()

    def test_live_descendants_are_signaled_and_drained_before_reaping(self):
        child = Mock(pid=321, returncode=None, stdin=None, stdout=None, stderr=None)
        group_events = []
        observations = iter((True, True, True, False))

        def inspect_group(pid, _deadline, _settings, **_):
            self.assertEqual(pid, child.pid)
            self.assertIsNone(child.returncode)
            group_events.append("inspect")
            return next(observations)

        def signal_group(pid, signum):
            self.assertEqual((pid, signum), (child.pid, corpus.signal.SIGKILL))
            self.assertIsNone(child.returncode)
            group_events.append("signal")

        def reap(**_):
            child.returncode = 0
            group_events.append("reap")
            return 0

        child.wait.side_effect = reap
        with (
            patch.object(corpus.subprocess, "Popen", return_value=child),
            patch.object(corpus, "child_pipes", return_value=(0, b"")),
            patch.object(corpus.os, "waitid", return_value=object()),
            patch.object(corpus.os, "killpg", side_effect=signal_group),
            patch.object(corpus, "group_has_live_descendants", side_effect=inspect_group),
            patch.object(corpus.time, "sleep"),
        ):
            with self.assertRaises(corpus.ChildFailure):
                corpus.bounded_child([], {}, 5, corpus.default_settings())
        self.assertEqual(group_events, ["inspect", "inspect", "signal", "inspect", "signal", "inspect", "reap"])

    def test_terminal_group_leader_and_zombies_are_drained_without_signals(self):
        child = Mock(pid=321, returncode=None, stdin=None, stdout=None, stderr=None)
        with (
            patch.object(corpus.os, "waitid", return_value=object()),
            patch.object(corpus, "process_snapshot", return_value=b"321 321 Zs\n654 321 Z+\n987 987 R\n"),
            patch.object(corpus.os, "killpg") as signal_group,
        ):
            corpus.stop_child_group(child, corpus.default_settings())
        child.wait.assert_called_once_with()
        signal_group.assert_not_called()

    def test_leader_exit_during_snapshot_requires_a_fresh_group_check(self):
        child = Mock(pid=321, returncode=None)
        terminal = object()
        snapshots = iter((
            (0, b"321 321 R\n"),
            (0, b"321 321 Zs\n654 321 R\n"),
            (1, b"321 321 Zs\n654 321 Z\n"),
        ))

        def inspect_group(*_args, **_options):
            signals, snapshot = next(snapshots)
            child.wait.assert_not_called()
            self.assertEqual(signal_group.call_count, signals)
            return snapshot

        with (
            patch.object(corpus.os, "waitid", side_effect=[None] + [terminal] * 5),
            patch.object(corpus, "process_snapshot", side_effect=inspect_group) as probe,
            patch.object(corpus.os, "killpg") as signal_group,
            patch.object(corpus.time, "monotonic", return_value=0),
            patch.object(corpus.time, "sleep"),
        ):
            corpus.stop_child_group(child, corpus.default_settings())
        self.assertEqual(probe.call_count, 3)
        signal_group.assert_called_once_with(child.pid, corpus.signal.SIGKILL)
        child.wait.assert_called_once_with()

    def test_unresolved_cleanup_preserves_child_ownership(self):
        for failure in ("lost ownership", "failed probe", "missing anchor", "deadline"):
            with self.subTest(failure=failure), patch.object(corpus, "unresolved_child", None):
                child = Mock(pid=321, returncode=None, stdin=None, stdout=None, stderr=None)
                settings = corpus.default_settings()
                now = 0

                def elapse(_):
                    nonlocal now
                    now = settings.cleanup_timeout

                def process_snapshot(*_, **_options):
                    if failure == "failed probe":
                        raise OSError("Example private detail")
                    if failure == "missing anchor":
                        return b"654 321 R\n"
                    return b"321 321 Zs\n654 321 R\n"

                with (
                    patch.object(corpus.subprocess, "Popen", return_value=child) as popen,
                    patch.object(corpus, "child_pipes", side_effect=corpus.ChildFailure),
                    patch.object(corpus, "process_snapshot", side_effect=process_snapshot),
                    patch.object(corpus.os, "waitid", return_value=object(),
                                 side_effect=ChildProcessError if failure == "lost ownership" else None),
                    patch.object(corpus.time, "monotonic", side_effect=lambda: now),
                    patch.object(corpus.time, "sleep", side_effect=elapse),
                    patch.object(corpus.os, "killpg") as signal_group,
                ):
                    with self.assertRaises(corpus.ChildCleanupUnresolved):
                        corpus.bounded_child([], {}, 5, settings)
                    self.assertIs(corpus.unresolved_child, child)
                    with self.assertRaises(corpus.ChildCleanupUnresolved):
                        corpus.bounded_child([], {}, 5, settings)
                popen.assert_called_once()
                child.wait.assert_not_called()
                if failure == "deadline":
                    signal_group.assert_called_once_with(child.pid, corpus.signal.SIGKILL)
                else:
                    signal_group.assert_not_called()

    def test_process_snapshot_capture_is_bounded(self):
        snapshot = Mock(returncode=None, stdin=None, stdout=None, stderr=None)
        settings = corpus.default_settings()
        with (
            patch.object(corpus.subprocess, "Popen", return_value=snapshot),
            patch.object(corpus, "child_pipes", side_effect=corpus.ChildFailure) as capture,
            patch.object(corpus.time, "monotonic", return_value=0),
        ):
            with self.assertRaises(corpus.ChildFailure):
                corpus.process_snapshot(2, settings, interruptible=False)
        capture.assert_called_once_with(snapshot, b"", settings.max_process_snapshot_bytes, 2, settings, interruptible=False)
        snapshot.kill.assert_called_once_with()
        snapshot.wait.assert_called_once_with(timeout=settings.cleanup_timeout)

    def test_sigchld_ownership_is_required_before_spawning(self):
        with (
            patch.object(corpus.signal, "getsignal", return_value=corpus.signal.SIG_IGN) as handler,
            patch.object(corpus.signal, "signal") as reset,
            patch.object(corpus.subprocess, "Popen") as popen,
        ):
            with self.assertRaises(corpus.ChildFailure):
                corpus.bounded_child([], {}, 5, corpus.default_settings())
            popen.assert_not_called()
            reset.assert_not_called()

            def check_spawn(*_, **_options):
                reset.assert_called_once_with(corpus.signal.SIGCHLD, corpus.signal.SIG_DFL)
                raise OSError()

            handler.return_value = corpus.signal.SIG_DFL
            popen.side_effect = check_spawn
            with self.assertRaises(OSError):
                corpus.bounded_child([], {}, 5, corpus.default_settings())

    @isolated
    def test_child_result_and_diagnostics_are_separate(self):
        command = [sys.executable, "-c", "import os; os.write(1, b'result'); os.write(2, b'Example')"]
        settings = corpus.default_settings()
        self.assertEqual(corpus.bounded_child(command, {}, 5, settings, stdout_limit=6), (0, b"result"))
        with self.assertRaises(corpus.ChildFailure):
            corpus.bounded_child(command, {}, 5, settings, stdout_limit=5)

    @isolated
    def test_native_worker_hides_a_noisy_generator_forced_exit(self):
        node = shutil.which("node")
        self.assertIsNotNone(node, "The source fixture requires the release host's Node")
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            generator = root / "localizations/gen/generate.mjs"
            generator.parent.mkdir(parents=True)
            generator.write_text(
                'import { writeSync } from "node:fs";\n'
                'export function build() { writeSync(1, "Example draft ID\\n"); '
                'writeSync(2, "Example private quoted text\\n"); process.exit(17); }\n',
                encoding="utf-8",
            )
            args = ["--native-localizations", str(root), str(Path(__file__).resolve()), node]
            result = subprocess.run(
                [sys.executable, str(Path(corpus.__file__).resolve()), *args],
                input=b"",
                capture_output=True,
                env={},
                timeout=10,
                check=False,
            )
            self.assertEqual(result.returncode, 1)
            self.assertEqual(result.stdout, b"")
            self.assertEqual(result.stderr, (corpus.GENERATOR_ERROR + "\n").encode())

            generator.write_text(
                'export function build() { console.log("Example diagnostic"); '
                'return {"example.json": "{}"}; }\n',
                encoding="utf-8",
            )
            (root / "example.json").write_bytes(b"{}")
            with patch.object(corpus, "run_matcher", return_value=0) as matcher:
                self.assertEqual(corpus.main(args, io.BytesIO()), 0)
            self.assertEqual(records(matcher.call_args.args[1]), ["example.json"])


if __name__ == "__main__":
    unittest.main()
