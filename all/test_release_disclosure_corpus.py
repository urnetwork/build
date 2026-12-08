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
# The real go and sidecarctl a fixture run was given (--go, --matcher).
GO_ENV = "UR_RELEASE_DISCLOSURE_GO"
MATCHER_ENV = "UR_RELEASE_DISCLOSURE_MATCHER"
# sidecar/cli's Makefile recipes as a release has them: ur for each of TARGETS, ur-engine for each of ENGINE_TARGETS.
UR_BUILD_ENV = ("env GOFLAGS=-mod=readonly GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch "
                "GOEXPERIMENT=greenteagc")
UR_RECIPES = "".join(
    f"{name}:\n"
    f"\t@set -e; for target in $({targets}); do \\\n"
    "\t\tos=$${target%/*}; arch=$${target#*/}; suffix=; \\\n"
    '\t\tif [ "$$os" = windows ]; then suffix=.exe; fi; \\\n'
    f'\t\techo "{binary} $$os/$$arch"; \\\n'
    f"\t\t{UR_BUILD_ENV} \\\n"
    f'\t\t\t$(GO) build -trimpath {tags}-ldflags "-w -s" -o "$(OUT)/$$os/$$arch/{binary}$$suffix" . ; \\\n'
    "\tdone\n\n"
    for name, targets, binary, tags in [("build", "TARGETS", "ur", ""),
                                        ("engine", "ENGINE_TARGETS", "ur-engine", "-tags ur_engine ")]
)


def ur_makefile(targets, engine_targets, recipes=UR_RECIPES):
    """A synthetic sidecar/cli/Makefile building ur for targets and ur-engine for engine_targets."""
    return (f"GO ?= go\nOUT ?= build\nTARGETS ?= {targets}\nENGINE_TARGETS ?= {engine_targets}\n\n"
            ".PHONY: build engine\n\n" + recipes)


# A synthetic ur's Makefile: two builds of ur and one of ur-engine.
UR_MAKEFILE = ur_makefile("linux/amd64 windows/arm64", "linux/amd64")


def ur_tree(directory, files=None, makefile=UR_MAKEFILE):
    """A synthetic sidecar repo under directory: cli/Makefile and files, by path."""
    root = Path(directory).resolve() / "sidecar"
    (root / "cli").mkdir(parents=True)
    (root / "cli/Makefile").write_text(makefile)
    for path, data in (files or {}).items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_bytes(data)
    return root


def go_list_output(*packages):
    return "".join(json.dumps(package, indent="\t") + "\n" for package in packages).encode()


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

    def test_go_files_yield_their_string_literals_as_go_decodes_them(self):
        source = (
            '// A comment holding "Example Comment" and \'quotes\' and `ticks` is no literal.\n'
            "package sample\n\n"
            "/* Neither is \"Example Block\",\n nor 'this' */\n"
            "const (\n"
            '\tlabel = "Example\\tName\\u00e9\\x41\\101\\"q\\\\"\n'
            "\traw   = `Example raw\r\nline \"quoted\" // kept`\n"
            '\turl   = "http://example.test/*kept*/"\n'
            "\tquote = '\"'\n"
            "\ttick  = '`'\n"
            "\tslash = '\\''\n"
            "\twide  = '\\U0001F600'\n"
            '\tbytes = "\\xff\\xfeExample"\n'
            ")\n\n"
            "type row struct {\n\tName string `json:\"example_name\"`\n}\n\n"
            "var division = 4 / 2 // \"Example Trailing\"\n"
            'var joined = "Example " + "Joined"\n'
            'var empty = ""\n'
        )
        self.assertEqual(list(corpus.decoded_strings(source.encode(), "go")), [
            'Example\tName\u00e9AA"q\\',
            'Example raw\nline "quoted" // kept',
            "http://example.test/*kept*/",
            "\ufffd\ufffdExample",
            'json:"example_name"',
            "Example ",
            "Joined",
            "",
        ])

    def test_go_files_that_do_not_lex_fail_the_scan(self):
        for source in [
            'var a = "Example',
            'var a = "Example\nName"',
            "var a = `Example",
            "/* Example",
            'var a = "Example\\q"',
            "var a = \"Example\\'\"",
            "var a = '\\\"'",
            'var a = "\\ud800"',
            'var a = "\\U00110000"',
            'var a = "\\400"',
            'var a = "\\x4"',
            "var a = 'x",
            "var a = ''",
        ]:
            with self.subTest(source=source), self.assertRaises(corpus.InvalidCorpus):
                list(corpus.decoded_strings(source.encode(), "go"))
        with self.assertRaises(UnicodeDecodeError):
            list(corpus.decoded_strings(b'var a = "\xff"', "go"))

    def test_binary_files_yield_their_text_between_nul_bytes_and_newlines(self):
        data = b"\x00\x00Example\xffName\nOther line\x00\x00\x01Tail"
        self.assertEqual(list(corpus.decoded_strings(data, "binary")), ["Example\ufffdName", "Other line", "\x01Tail"])
        self.assertEqual(list(corpus.decoded_strings(b"\x00\n\x00", "binary")), [])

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

    def test_ur_builds_are_the_makefiles_targets_and_engine_targets(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = ur_tree(temporary)
            root_fd = corpus.open_corpus_root(root)
            try:
                builds = [("linux", "amd64", ""), ("windows", "arm64", ""), ("linux", "amd64", "ur_engine")]
                self.assertEqual(corpus.ur_configurations(root_fd, corpus.default_settings()), builds)
                # a recipe that runs no go build changes nothing
                (root / "cli/Makefile").write_text(UR_MAKEFILE + "clean:\n\t@echo clean\n")
                self.assertEqual(corpus.ur_configurations(root_fd, corpus.default_settings()), builds)
                for makefile in [
                    # the targets
                    UR_MAKEFILE.replace("ENGINE_TARGETS ?= linux/amd64\n", ""),
                    UR_MAKEFILE.replace("TARGETS ?= linux/amd64 windows/arm64\n", ""),
                    ur_makefile("", "linux/amd64"),
                    UR_MAKEFILE + "TARGETS ?= linux/arm64\n",
                    ur_makefile("linux/amd64 ../example", "linux/amd64"),
                    ur_makefile("linux", "linux/amd64"),
                    UR_MAKEFILE.replace("TARGETS ?=", "TARGETS :=", 1),
                    # the builds, each of which must be the one this scan lists
                    ur_makefile("linux/amd64", "linux/amd64", recipes=""),
                    UR_MAKEFILE + "other:\n\t$(GO) build -o other .\n",
                    UR_MAKEFILE.replace("$(ENGINE_TARGETS)", "$(TARGETS)"),
                    UR_MAKEFILE.replace("-tags ur_engine ", ""),
                    UR_MAKEFILE.replace("-tags ur_engine", "-tags ur_engine,example"),
                    UR_MAKEFILE.replace("-tags ur_engine", "-tags ur_engine -tags example"),
                    UR_MAKEFILE.replace("-tags ur_engine", "-tags=ur_engine"),
                    UR_MAKEFILE.replace("build -trimpath -ldflags", "build -trimpath -tags example -ldflags", 1),
                    UR_MAKEFILE.replace("GOEXPERIMENT=greenteagc", "GOEXPERIMENT=example", 1),
                    UR_MAKEFILE.replace("CGO_ENABLED=0", "CGO_ENABLED=1", 1),
                    UR_MAKEFILE.replace("GOFLAGS=-mod=readonly", "GOFLAGS=-tags=example", 1),
                    UR_MAKEFILE.replace("GOOS=$$os", "GOOS=$$os GODEBUG=example", 1),
                ]:
                    self.assertNotEqual(makefile, UR_MAKEFILE)
                    (root / "cli/Makefile").write_text(makefile)
                    with self.subTest(makefile=makefile), self.assertRaises(corpus.InvalidCorpus):
                        corpus.ur_configurations(root_fd, corpus.default_settings())
                (root / "cli/Makefile").unlink()
                with self.assertRaises(FileNotFoundError):
                    corpus.ur_configurations(root_fd, corpus.default_settings())
            finally:
                os.close(root_fd)

    def test_ur_inventory_holds_every_file_each_build_compiles_under_the_root(self):
        files = {
            "cli/main.go": b'package main\n\nconst help = "Example help"\n',
            "cli/ids.json": b'{"ids": ["example"]}',
            "root.go": b"package sidecar\n",
            "root_windows.go": b"package sidecar\n",
            "skill/SKILL.md": b"Example skill\n",
            "tables.bin": b"\x00\xffExample\x00",
            "third_party/mod/mod.go": b"package mod\n",
        }
        with tempfile.TemporaryDirectory() as temporary:
            root = ur_tree(temporary, files)
            go = Path(temporary).resolve() / "go-fixture"
            go.write_text("")
            calls = []

            def go_list(command, env, timeout, settings, **options):
                calls.append((command, env, timeout, options))
                return 0, go_list_output(
                    {"Dir": "/goroot-fixture/src/fmt", "GoFiles": ["print.go"]},
                    # a sibling whose name starts as the root's does is not under it
                    {"Dir": str(root) + "-other", "GoFiles": ["other.go"]},
                    {"Dir": str(root / "third_party/mod"), "GoFiles": ["mod.go"]},
                    {"Dir": str(root), "GoFiles": ["root.go"] + (["root_windows.go"] if env["GOOS"] == "windows" else []),
                     "EmbedFiles": ["skill/SKILL.md", "tables.bin"]},
                    {"Dir": str(root / "cli") + "/", "GoFiles": ["main.go"], "EmbedFiles": ["ids.json"]},
                )

            environment = {"HOME": "/home-fixture", "GOCACHE": "/cache-fixture", "GOFLAGS": "-tags=example",
                           "GOWORK": "/work-fixture", "GONOSUMDB": "*", "GITHUB_API_KEY": "fixture-secret"}
            settings = corpus.default_settings()
            root_fd = corpus.open_corpus_root(root)
            try:
                with patch.dict(os.environ, environment, clear=True), patch.object(corpus, "bounded_child", side_effect=go_list):
                    entries = corpus.ur_inventory(root, root_fd, str(go), settings)
            finally:
                os.close(root_fd)
        self.assertEqual(entries, [file_entry(path, files[path], format_name) for path, format_name in [
            ("cli/ids.json", "json"), ("cli/main.go", "go"), ("root.go", "go"), ("root_windows.go", "go"),
            ("skill/SKILL.md", "text"), ("tables.bin", "binary"), ("third_party/mod/mod.go", "go")]])
        # one go list for each build, in cli, in the Makefile's build environment with the caches' variables alone
        builds = [("linux", "amd64", []), ("windows", "arm64", []), ("linux", "amd64", ["-tags", "ur_engine"])]
        self.assertEqual(len(calls), len(builds))
        for (command, env, timeout, options), (goos, goarch, tags) in zip(calls, builds):
            self.assertEqual(command, [str(go), "list", "-deps", "-json=Dir,GoFiles,CgoFiles,EmbedFiles", *tags, "."])
            self.assertEqual(env, {"HOME": "/home-fixture", "GOCACHE": "/cache-fixture", "GOFLAGS": "-mod=readonly",
                                   "GOWORK": "off", "GOTOOLCHAIN": "local", "CGO_ENABLED": "0",
                                   "GOEXPERIMENT": "greenteagc", "GOOS": goos, "GOARCH": goarch})
            self.assertEqual((timeout, options), (settings.go_list_timeout, {
                "stdout_limit": settings.max_go_list_bytes, "cwd": str(root / "cli")}))

    def test_ur_inventory_refuses_a_listing_it_cannot_trust(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = ur_tree(temporary, {"cli/main.go": b"package main\n", "outside.txt": b"Example"})
            go = Path(temporary).resolve() / "go-fixture"
            go.write_text("")
            ur = {"Dir": str(root / "cli"), "GoFiles": ["main.go"]}
            cases = [
                ((0, go_list_output({"Dir": str(root), "GoFiles": ["main.go"]})), corpus.InvalidCorpus),
                ((1, go_list_output(ur)), corpus.ChildFailure),
                ((0, go_list_output(dict(ur, ImportPath="example.test/cli"))), corpus.InvalidCorpus),
                ((0, go_list_output(dict(ur, Dir="cli"))), corpus.InvalidCorpus),
                ((0, go_list_output(dict(ur, GoFiles="main.go"))), corpus.InvalidCorpus),
                ((0, go_list_output(dict(ur, GoFiles=[""]))), corpus.InvalidCorpus),
                ((0, go_list_output(dict(ur, EmbedFiles=["../outside.txt"]))), corpus.InvalidCorpus),
                ((0, go_list_output(dict(ur, EmbedFiles=["./main.go"]))), corpus.InvalidCorpus),
                ((0, go_list_output(ur)[:-3]), ValueError),
                ((0, b'{"Dir": "/x", "Dir": "/y"}'), corpus.InvalidCorpus),
                ((0, go_list_output(dict(ur, GoFiles=["missing.go"]))), FileNotFoundError),
            ]
            root_fd = corpus.open_corpus_root(root)
            try:
                for answer, failure in cases:
                    with (
                        self.subTest(answer=answer),
                        patch.object(corpus, "bounded_child", return_value=answer),
                        patch.object(corpus, "read_corpus_file", wraps=corpus.read_corpus_file) as reads,
                        self.assertRaises(failure),
                    ):
                        corpus.ur_inventory(root, root_fd, str(go), corpus.default_settings())
                    # nothing past the root is ever opened
                    self.assertTrue(all(".." not in call.args[1] for call in reads.call_args_list))
            finally:
                os.close(root_fd)

    def test_ur_sources_failures_are_one_fixed_line(self):
        here = Path(__file__).resolve()
        args = ["--ur-sources", str(here.parent), str(here), str(here)]
        for failure, expected in [
            (corpus.ChildFailure(), corpus.UR_SOURCES_ERROR),
            (corpus.InvalidCorpus(), corpus.UR_SOURCES_ERROR),
            (OSError("Example private path"), corpus.UR_SOURCES_ERROR),
            (ValueError("Example private text"), corpus.UR_SOURCES_ERROR),
            (corpus.ChildCleanupUnresolved(), corpus.CLEANUP_ERROR),
        ]:
            output = io.StringIO()
            with (
                self.subTest(failure=failure),
                patch.object(corpus, "ur_inventory", side_effect=failure),
                patch.object(corpus, "run_matcher") as matcher,
                contextlib.redirect_stderr(output),
            ):
                self.assertEqual(corpus.main(args, io.BytesIO()), 1)
                matcher.assert_not_called()
            self.assertEqual(output.getvalue(), expected + "\n")
        output = io.StringIO()
        with contextlib.redirect_stderr(output):
            self.assertEqual(corpus.main(args[:3], io.BytesIO()), 64)
            self.assertEqual(corpus.main(args[:3] + ["go"], io.BytesIO()), 64)
        self.assertEqual(output.getvalue(), (corpus.USAGE + "\n") * 2)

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

    @isolated
    @unittest.skipUnless(os.environ.get(GO_ENV), "needs --go=<go> on the fixture run")
    def test_ur_sources_lists_what_each_release_build_compiles(self):
        # A synthetic sidecar repo laid out as the real one is: the root module, and cli's module replacing it with ../.
        # A release builds ur for darwin/arm64 and windows/amd64 and ur-engine for linux/amd64 here, so the windows
        # file and the engine's main are compiled and scanned; the test file and the staging build's file never are.
        files = {
            "go.mod": b"module example.test/sidecar\n\ngo 1.22\n",
            "root.go": (b'package sidecar\n\nimport _ "embed"\n\n//go:embed words.txt\nvar Words string\n\n'
                        b'// Label is not "Synthetic comment text".\nconst Label = "Synthetic root label"\n'),
            "root_windows.go": b'package sidecar\n\nconst windowsLabel = "Synthetic windows label"\n',
            "root_staging.go": (b"//go:build sidecar_compute_staging\n\npackage sidecar\n\n"
                                b'const stagingLabel = "Synthetic staging-only label"\n'),
            "root_test.go": b'package sidecar\n\nconst testLabel = "Synthetic test-only label"\n',
            "words.txt": b"Synthetic embedded word\n",
            "cli/go.mod": (b"module example.test/sidecar/cli\n\ngo 1.22\n\nrequire example.test/sidecar v0.0.0\n\n"
                           b"replace example.test/sidecar => ../\n"),
            "cli/main.go": (b'//go:build !ur_engine\n\npackage main\n\nimport "example.test/sidecar"\n\n'
                            b'func main() { println("Synthetic help line", sidecar.Label, sidecar.Words) }\n'),
            "cli/main_engine.go": b'//go:build ur_engine\n\npackage main\n\nfunc main() { println("Synthetic engine line") }\n',
        }
        makefile = ur_makefile("darwin/arm64 windows/amd64", "linux/amd64")
        go = os.environ[GO_ENV]
        with tempfile.TemporaryDirectory() as temporary:
            root = ur_tree(temporary, files, makefile)
            root_fd = corpus.open_corpus_root(root)
            try:
                entries = corpus.ur_inventory(root, root_fd, go, corpus.default_settings())
            finally:
                os.close(root_fd)
            self.assertEqual({entry["path"]: entry["format"] for entry in entries}, {
                "cli/main.go": "go", "cli/main_engine.go": "go", "root.go": "go", "root_windows.go": "go",
                "words.txt": "text"})

            args = ["--ur-sources", str(root), str(Path(__file__).resolve()), go]
            with patch.object(corpus, "run_matcher", return_value=0) as matcher:
                self.assertEqual(corpus.main(args, io.BytesIO()), 0)
            strings = records(matcher.call_args.args[1])
            for expected in ("Synthetic help line", "Synthetic root label", "Synthetic windows label",
                             "Synthetic engine line", "Synthetic embedded word"):
                self.assertIn(expected, strings)
            for absent in ("Synthetic comment text", "Synthetic staging-only label", "Synthetic test-only label"):
                self.assertFalse(any(absent in value for value in strings), absent)

            # with the real sidecarctl: a registry entry ur prints stops the release; one only the staging build or a
            # test holds does not
            if not os.environ.get(MATCHER_ENV):
                return
            args[2] = os.environ[MATCHER_ENV]
            registry = Path(temporary).resolve() / "registry"
            for entry, status, message in [
                ("SYNTHETIC-engine line", 1, "Production release disclosure corpus contains staging-only text.\n"),
                ("Synthetic staging-only label\nSynthetic test-only label", 0, ""),
            ]:
                registry.write_text(entry + "\n")
                output = io.StringIO()
                with (
                    self.subTest(entry=entry),
                    patch.dict(os.environ, {corpus.REGISTRY_ENV: str(registry)}),
                    contextlib.redirect_stderr(output),
                ):
                    self.assertEqual(corpus.main(args, io.BytesIO()), status)
                self.assertEqual(output.getvalue(), message)


if __name__ == "__main__":
    unittest.main()
