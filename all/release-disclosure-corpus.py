#!/usr/bin/env python3
"""Verify a release producer's explicit file inventory and stream its strings to a matcher.

usage: release-disclosure-corpus.py [--native-localizations] <absolute-root> <absolute-matcher> [<absolute-node>]
       release-disclosure-corpus.py --ur-sources <absolute-sidecar-root> <absolute-matcher> <absolute-go>

The inventory, one JSON document of schema 1 listing each file's path, format and SHA-256, comes on standard input,
or with --native-localizations from the shared localization generator through release-app-localization-corpus.mjs,
or with --ur-sources from go list: every Go file and embedded file under the sidecar repo that a release build of ur or
ur-engine compiles, for each target sidecar/cli's Makefile builds (its TARGETS, and its ENGINE_TARGETS with the
ur_engine tag) in the Makefile's build environment. Those hold every string ur prints but what reaches it at run time:
its help, each command's usage and summary, its listings' labels and its errors. The compute policy it lists from is
the production policy's release copy, which the release scans on its own. A Go file's strings are its string literals
as Go decodes them, never a comment or an identifier; an embedded file's are its JSON strings where it is JSON, else
its lines, or where it is not UTF-8 its text between NUL bytes and newlines.
Each listed file is opened under the pinned root, checked against its digest, decoded by its format and sent to the
matcher as one JSON string per line: the matcher is server's sidecarctl, run as `<matcher> compute policy
scan-corpus` with the operator's registry (UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE) and nothing else in its
environment. It exits 0 only after reading the whole valid stream, 65 for staging-only text and 66 for a missing or
invalid registry. Every refusal here is one fixed line, which never repeats a registry entry, a path or a string.

Each child starts in a process group of its own inside this process's session, so the group is drained before its
leader is reaped. A cleanup this process cannot confirm keeps the leader unreaped and refuses every later child.
The custody of what is left once this process exits is release-disclosure-supervisor.py's, which runs the scan as
the leader of its own session and drains that session before it reaps the scan.

The limits and times are a Settings object's, which default_settings() alone fills in (QD-702).
"""

import dataclasses
import hashlib
import itertools
import json
import os
import re
import selectors
import signal
import stat
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
from contextlib import suppress
from pathlib import Path


class InvalidCorpus(Exception):
    pass


class ChildFailure(Exception):
    pass


class ChildCleanupUnresolved(Exception):
    pass


class JSONFields(list):
    """Retains repeated JSON member names and their values."""


@dataclasses.dataclass
class Settings:
    """The scan's limits and times."""

    # The inventory manifest, bytes.
    max_manifest_bytes: int
    # Files one inventory lists.
    max_files: int
    # One file's bytes as read.
    max_file_bytes: int
    # One file's decoded strings, their UTF-8 bytes summed, its path included.
    max_file_decoded_bytes: int
    # The whole corpus, read and decoded alike.
    max_corpus_bytes: int
    # The records the matcher reads, bytes.
    max_wire_bytes: int
    # One read from or write to a pipe, bytes.
    chunk_bytes: int
    # A child's diagnostics read and discarded, bytes, past which the child fails.
    max_diagnostic_bytes: int
    # One process table snapshot, bytes.
    max_process_snapshot_bytes: int
    # What one go list run over ur's packages prints, bytes.
    max_go_list_bytes: int
    # Seconds the inventory may take to arrive on standard input.
    manifest_timeout: float
    # Seconds the localization generator's worker may run.
    generator_timeout: float
    # Seconds one go list run over ur's packages may take, a cold module cache's downloads among them.
    go_list_timeout: float
    # Seconds the matcher may run.
    matcher_timeout: float
    # Seconds a child's group may take to drain once the child has failed.
    cleanup_timeout: float
    # Seconds between checks of a child's exit and its group.
    child_poll_interval: float
    # Seconds one wait on a pipe may last before the deadline and an interrupt are checked again.
    select_interval: float


def default_settings():
    """The scan's defaults, the only place one is set: a new object on each call."""
    return Settings(
        max_manifest_bytes=1024 * 1024,
        max_files=4096,
        max_file_bytes=32 * 1024 * 1024,
        max_file_decoded_bytes=32 * 1024 * 1024,
        max_corpus_bytes=256 * 1024 * 1024,
        max_wire_bytes=256 * 1024 * 1024,
        chunk_bytes=64 * 1024,
        max_diagnostic_bytes=64 * 1024,
        max_process_snapshot_bytes=4 * 1024 * 1024,
        max_go_list_bytes=16 * 1024 * 1024,
        manifest_timeout=15,
        generator_timeout=120,
        go_list_timeout=300,
        matcher_timeout=60,
        cleanup_timeout=2,
        child_poll_interval=0.025,
        select_interval=0.25,
    )


FORMATS = {"android-xml", "apple-strings", "binary", "gettext", "go", "json", "text", "xml"}
DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
REGISTRY_ENV = "UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE"
# The matcher's command words after its path: sidecarctl's corpus scan.
MATCHER_WORDS = ("compute", "policy", "scan-corpus")
CORPUS_ERROR = "Production release disclosure corpus is invalid or unavailable."
GENERATOR_ERROR = "Production app localization inventory is invalid or unavailable."
UR_SOURCES_ERROR = "Production ur source inventory is invalid or unavailable."
MATCHER_ERROR = "Production release disclosure scan failed."
CLEANUP_ERROR = "Production release disclosure scan could not confirm child process cleanup."
DIGEST = re.compile(r"[0-9a-f]{64}\Z")
QUOTED = r'"(?:[^"\\\x00-\x1f]|\\.)*"'
APPLE_ENTRY = re.compile(
    rf'\s*(?:(?P<comment>/\*.*?\*/|//[^\n]*)|(?P<key>{QUOTED})\s*=\s*(?P<value>{QUOTED})\s*;)',
    re.DOTALL,
)
GETTEXT_FIELD = re.compile(rf"(?:msgctxt|msgid|msgid_plural|msgstr(?:\[[0-9]+\])?)\s+({QUOTED})")
GETTEXT_CONTINUATION = re.compile(QUOTED)
ANDROID_ESCAPES = {"\\": "\\", '"': '"', "'": "'", "n": "\n", "t": "\t"}
# The whitespace set in Localizations' AAPT normalization check.
ANDROID_WHITESPACE = frozenset("\t\n\v\f\r        "
                               "          　﻿")
RESOURCE_VALUE_TAGS = {"string", "item", "value"}
# Where a Go file's next comment, rune literal or string literal starts (the Go specification's lexical elements).
GO_TOKEN = re.compile(r'//|/\*|["\'`]')
GO_INTERPRETED = re.compile(r'"((?:[^"\\\n]|\\[^\n])*)"')
GO_RUNE = re.compile(r"'((?:[^'\\\n]|\\[^\n])+)'")
GO_ESCAPE = re.compile(r"\\(?:([abfnrtv\\'\"])|x([0-9A-Fa-f]{2})|([0-7]{3})|u([0-9A-Fa-f]{4})|U([0-9A-Fa-f]{8}))")
GO_SIMPLE_ESCAPES = {"a": "\a", "b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v",
                     "\\": "\\", "'": "'", '"': '"'}
# Where a binary file's text breaks.
BINARY_BREAK = re.compile("[\x00\n]")
# ur's main package under the sidecar repo, and its Makefile, whose TARGETS and ENGINE_TARGETS lines name what a
# release builds: ur for each of TARGETS and ur-engine, the same package with UR_ENGINE_TAGS, for each of
# ENGINE_TARGETS (build-ur.sh runs its build and engine targets).
UR_PACKAGE = "cli"
UR_MAKEFILE = "cli/Makefile"
UR_ENGINE_TAGS = "ur_engine"
MAKEFILE_TARGETS = re.compile(r"(?m)^(TARGETS|ENGINE_TARGETS) \?= *(.*?) *$")
GO_TARGET = re.compile(r"[a-z0-9]+/[a-z0-9]+\Z")
# What go list prints of each package ur compiles: its directory and the files it compiles from there.
GO_LIST_FIELDS = "Dir,GoFiles,CgoFiles,EmbedFiles"
# The variables go list takes from this process's environment: where the toolchain, the module and build caches,
# the go env file, the module proxy and checksum database and the temporary files are. Nothing that turns a module
# check off, and nothing else: the release's own secrets stay out.
GO_ENVIRONMENT = ("HOME", "GOROOT", "GOPATH", "GOMODCACHE", "GOCACHE", "GOENV", "GOPROXY", "GOSUMDB", "GOTMPDIR",
                  "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME")
# The build environment sidecar/cli's Makefile gives each release build, which go list takes in its place.
GO_BUILD_ENVIRONMENT = {"GOFLAGS": "-mod=readonly", "GOWORK": "off", "GOTOOLCHAIN": "local", "CGO_ENABLED": "0",
                        "GOEXPERIMENT": "greenteagc"}
# A recipe of the Makefile that runs go build: the targets it loops over, the environment its env sets, and go build's
# flags before -o. ur_configurations holds each to the build this scan lists, so a Makefile that builds otherwise
# fails the scan rather than leaving it to list files no release compiles.
MAKEFILE_BUILD = re.compile(
    r"(?m)^\t@set -e; for target in \$\((TARGETS|ENGINE_TARGETS)\); do \\\n"
    r"(?:\t\t(?!env )[^\n]*\\\n)*"
    r"\t\tenv ([^\n\\]*?) *\\\n"
    r"\t+\$\(GO\) build ([^\n]*?) -o "
)
# The matcher's exit statuses beside 0.
MATCH = 65
INVALID_REGISTRY = 66
interrupted = False
# Retain the Popen object when cleanup is uncertain. Its destructor can otherwise reap the group leader.
unresolved_child = None

NATIVE_WORKER = '''
import { lstatSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
process.stdout.write = process.stderr.write.bind(process.stderr);
const [, helper, root, device, inode] = process.argv;
function requireRoot() {
    const directory = lstatSync(root, { bigint: true });
    if (!directory.isDirectory() ||
        directory.dev !== BigInt(device) || directory.ino !== BigInt(inode)) {
        throw new Error("App localization root changed.");
    }
}
requireRoot();
const { nativeLocalizationInventory } = await import(pathToFileURL(helper));
const manifest = await nativeLocalizationInventory(root);
requireRoot();
writeFileSync(1, JSON.stringify(manifest) + "\\n");
'''


def unique_object(pairs):
    value = dict(pairs)
    if len(value) != len(pairs):
        raise InvalidCorpus()
    return value


def invalid_constant(_):
    raise InvalidCorpus()


def inventory_path_allowed(path):
    """Whether path names a file under the root as an inventory may: relative, with "/" between its parts, none
    empty, "." or "..", and no NUL or backslash."""
    return "\\" not in path and "\x00" not in path and all(part not in ("", ".", "..") for part in path.split("/"))


def read_inventory(data, settings):
    if len(data) > settings.max_manifest_bytes:
        raise InvalidCorpus()
    manifest = json.loads(data.decode("utf-8"), object_pairs_hook=unique_object, parse_constant=invalid_constant)
    if not isinstance(manifest, dict) or manifest.keys() != {"schema", "files"}:
        raise InvalidCorpus()
    if type(manifest["schema"]) is not int or manifest["schema"] != 1:
        raise InvalidCorpus()
    files = manifest["files"]
    if not isinstance(files, list) or not 0 < len(files) <= settings.max_files:
        raise InvalidCorpus()

    seen = set()
    for entry in files:
        if not isinstance(entry, dict) or entry.keys() != {"path", "format", "sha256"}:
            raise InvalidCorpus()
        path, format_name, digest = entry["path"], entry["format"], entry["sha256"]
        if not all(isinstance(value, str) for value in (path, format_name, digest)):
            raise InvalidCorpus()
        if not inventory_path_allowed(path):
            raise InvalidCorpus()
        if path in seen or format_name not in FORMATS or not DIGEST.fullmatch(digest):
            raise InvalidCorpus()
        seen.add(path)
    return files


def open_directories(directory, parts):
    """Take ownership of directory and return the final opened directory."""
    try:
        for part in parts:
            child = os.open(part, DIRECTORY_FLAGS, dir_fd=directory)
            os.close(directory)
            directory = child
        return directory
    except BaseException:
        os.close(directory)
        raise


def open_corpus_root(root):
    if root.anchor != "/" or ".." in root.parts:
        raise InvalidCorpus()
    return open_directories(os.open("/", DIRECTORY_FLAGS), root.parts[1:])


def require_same_root(root, root_fd):
    observed = open_corpus_root(root)
    try:
        if not os.path.samestat(os.fstat(observed), os.fstat(root_fd)):
            raise InvalidCorpus()
    finally:
        os.close(observed)


def read_corpus_file(root_fd, relative_path, limit):
    *directories, name = relative_path.split("/")
    directory = open_directories(os.dup(root_fd), directories)
    try:
        descriptor = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=directory)
        with os.fdopen(descriptor, "rb") as source:
            metadata = os.fstat(source.fileno())
            if not stat.S_ISREG(metadata.st_mode) or metadata.st_size > limit:
                raise InvalidCorpus()
            data = source.read(limit + 1)
            if len(data) > limit:
                raise InvalidCorpus()
            return data
    finally:
        os.close(directory)


def json_strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, JSONFields):
        for key, child in value:
            yield key
            yield from json_strings(child)
    elif isinstance(value, list):
        for child in value:
            yield from json_strings(child)


def xml_root(text):
    # Generated resource files need only the predefined XML entities and
    # numeric references. A DTD could expand input before the decoded cap.
    if "<!DOCTYPE" in text:
        raise InvalidCorpus()
    return ET.fromstring(text)


def xml_strings(text):
    root = xml_root(text)
    for node in root.iter():
        yield from node.attrib.values()
        # Inline markup is part of a single resource value. The surrounding
        # resource table and sibling values are separate strings.
        if node.tag.rsplit("}", 1)[-1] in RESOURCE_VALUE_TAGS:
            descendants = iter(node.iter())
            next(descendants)
            if any(child.tag.rsplit("}", 1)[-1] in RESOURCE_VALUE_TAGS for child in descendants):
                raise InvalidCorpus()
            yield "".join(node.itertext())
        if node.text:
            yield node.text
        if node.tail:
            yield node.tail


def android_string(value):
    # Invert Localizations' androidEscape after XML entity decoding. It quotes
    # the whole string when AAPT would otherwise trim or collapse whitespace.
    quoted = value.startswith('"')
    if quoted:
        if len(value) < 2 or not value.endswith('"'):
            raise InvalidCorpus()
        value = value[1:-1]
    decoded = []
    characters = iter(value)
    pending_space = False
    for char in characters:
        if char == "\\":
            char = ANDROID_ESCAPES.get(next(characters, ""))
            if char is None:
                raise InvalidCorpus()
        elif char in "\"'":
            raise InvalidCorpus()
        elif not quoted and char in ANDROID_WHITESPACE:
            pending_space = bool(decoded)
            continue
        if pending_space:
            decoded.append(" ")
            pending_space = False
        decoded.append(char)
    return "".join(decoded)


def android_xml_strings(text):
    for node in xml_root(text).iter():
        yield from node.attrib.values()
        if node.tag in {"string", "item"}:
            # The generator escapes both angle brackets instead of inserting
            # inline XML nodes into resource values.
            if len(node):
                raise InvalidCorpus()
            yield android_string(node.text or "")


def apple_strings(text):
    offset = 0
    while offset < len(text):
        entry = APPLE_ENTRY.match(text, offset)
        if entry is None:
            if text[offset:].strip():
                raise InvalidCorpus()
            break
        offset = entry.end()
        if entry["comment"] is not None:
            yield entry["comment"]
        else:
            yield json.loads(entry["key"])
            yield json.loads(entry["value"])


def gettext_strings(text):
    value = None
    for line in text.split("\n"):
        field = line.strip()
        if not field or field.startswith("#"):
            if value is not None:
                yield "".join(value)
                value = None
            if field:
                yield field
            continue
        directive = GETTEXT_FIELD.fullmatch(field)
        if directive is not None:
            if value is not None:
                yield "".join(value)
            value = [json.loads(directive[1])]
        elif value is not None and GETTEXT_CONTINUATION.fullmatch(field):
            value.append(json.loads(field))
        else:
            raise InvalidCorpus()
    if value is not None:
        yield "".join(value)


def go_literal_value(body, quote):
    """A rune or interpreted string literal's body as Go decodes it: an octal or hex escape is one byte, every other
    escape and character its UTF-8, and bytes that are not UTF-8 read as U+FFFD, which no registry entry holds."""
    value = bytearray()
    at = 0
    while at < len(body):
        slash = body.find("\\", at)
        if slash < 0:
            value += body[at:].encode("utf-8")
            break
        value += body[at:slash].encode("utf-8")
        escape = GO_ESCAPE.match(body, slash)
        if escape is None:
            raise InvalidCorpus()
        simple, hexadecimal, octal, short, long = escape.groups()
        if simple is not None:
            # \' belongs to rune literals and \" to string literals alone
            if simple in "'\"" and simple != quote:
                raise InvalidCorpus()
            value += GO_SIMPLE_ESCAPES[simple].encode("utf-8")
        elif hexadecimal is not None:
            value.append(int(hexadecimal, 16))
        elif octal is not None:
            if int(octal, 8) > 255:
                raise InvalidCorpus()
            value.append(int(octal, 8))
        else:
            code = int(short or long, 16)
            if code > 0x10FFFF or 0xD800 <= code <= 0xDFFF:
                raise InvalidCorpus()
            value += chr(code).encode("utf-8")
        at = escape.end()
    return value.decode("utf-8", errors="replace")


def go_strings(text):
    """Each string literal of a Go file, raw or interpreted, as Go decodes it. Comments and rune literals are passed
    over whole, so a quote inside one starts nothing; a literal or comment left open fails the file."""
    at = 0
    while True:
        token = GO_TOKEN.search(text, at)
        if token is None:
            return
        start, kind = token.start(), token.group()
        if kind == "//":
            end = text.find("\n", start)
            at = len(text) if end < 0 else end + 1
        elif kind == "/*":
            end = text.find("*/", start + 2)
            if end < 0:
                raise InvalidCorpus()
            at = end + 2
        elif kind == "`":
            end = text.find("`", start + 1)
            if end < 0:
                raise InvalidCorpus()
            # a raw string's carriage returns are discarded from its value
            yield text[start + 1:end].replace("\r", "")
            at = end + 1
        elif kind == '"':
            literal = GO_INTERPRETED.match(text, start)
            if literal is None:
                raise InvalidCorpus()
            yield go_literal_value(literal[1], '"')
            at = literal.end()
        else:
            literal = GO_RUNE.match(text, start)
            if literal is None:
                raise InvalidCorpus()
            go_literal_value(literal[1], "'")
            at = literal.end()


def binary_strings(data):
    """A file that is not text: its runs between NUL bytes and newlines, bytes that are not UTF-8 read as U+FFFD."""
    for piece in BINARY_BREAK.split(data.decode("utf-8", errors="replace")):
        if piece:
            yield piece


def decoded_strings(data, format_name):
    if format_name == "binary":
        yield from binary_strings(data)
        return
    text = data.decode("utf-8")
    if format_name == "go":
        yield from go_strings(text)
    elif format_name == "android-xml":
        yield from android_xml_strings(text)
    elif format_name == "xml":
        yield from xml_strings(text)
    elif format_name == "json":
        value = json.loads(text, object_pairs_hook=JSONFields, parse_constant=invalid_constant)
        yield from json_strings(value)
    elif format_name == "apple-strings":
        yield from apple_strings(text)
    elif format_name == "gettext":
        yield from gettext_strings(text)
    elif format_name == "text":
        yield from text.split("\n")
    else:
        raise InvalidCorpus()


def corpus_wire(root_fd, files, settings):
    wire = bytearray()
    raw_total = 0
    decoded_total = 0
    for entry in files:
        path = entry["path"]
        data = read_corpus_file(root_fd, path, min(settings.max_file_bytes, settings.max_corpus_bytes - raw_total))
        raw_total += len(data)
        if hashlib.sha256(data).hexdigest() != entry["sha256"]:
            raise InvalidCorpus()
        decoded_file = 0
        for value in itertools.chain((path,), decoded_strings(data, entry["format"])):
            decoded_size = len(value.encode("utf-8"))
            decoded_file += decoded_size
            decoded_total += decoded_size
            if decoded_file > settings.max_file_decoded_bytes or decoded_total > settings.max_corpus_bytes:
                raise InvalidCorpus()
            record = json.dumps(value, ensure_ascii=False).encode("utf-8")
            if len(record) + 1 > settings.max_wire_bytes - len(wire):
                raise InvalidCorpus()
            wire.extend(record)
            wire.append(10)
    return wire


def remaining(deadline, *, interruptible=True):
    duration = deadline - time.monotonic()
    if (interruptible and interrupted) or duration <= 0:
        raise ChildFailure()
    return duration


def read_manifest_input(inventory, settings):
    deadline = time.monotonic() + settings.manifest_timeout
    descriptor = inventory.fileno()
    was_blocking = os.get_blocking(descriptor)
    os.set_blocking(descriptor, False)
    data = bytearray()
    try:
        # Poll accepts both redirected regular files and pipes. Read from the
        # descriptor directly so buffering cannot wait for a full read or EOF.
        with selectors.PollSelector() as watcher:
            watcher.register(descriptor, selectors.EVENT_READ)
            while True:
                if not watcher.select(min(remaining(deadline), settings.select_interval)):
                    continue
                available = settings.max_manifest_bytes - len(data)
                try:
                    block = os.read(descriptor, min(settings.chunk_bytes, available + 1))
                except BlockingIOError:
                    continue
                if not block:
                    remaining(deadline)
                    return bytes(data)
                if len(block) > available:
                    raise InvalidCorpus()
                data.extend(block)
    except ChildFailure:
        raise InvalidCorpus() from None
    finally:
        os.set_blocking(descriptor, was_blocking)


def observe_child_exit(child):
    try:
        return os.waitid(os.P_PID, child.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
    except ChildProcessError:
        raise ChildFailure() from None


def await_child_exit(child, deadline, settings):
    while observe_child_exit(child) is None:
        time.sleep(min(remaining(deadline), settings.child_poll_interval))


def process_snapshot(deadline, settings, *, interruptible):
    remaining(deadline, interruptible=interruptible)
    snapshot = subprocess.Popen(
        ["/bin/ps", "-axo", "pid=,pgid=,stat="],
        env={"LC_ALL": "C"}, stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0,
    )
    try:
        _, output = child_pipes(
            snapshot, b"", settings.max_process_snapshot_bytes, deadline, settings, interruptible=interruptible,
        )
        if snapshot.wait(timeout=remaining(deadline, interruptible=interruptible)):
            raise ChildFailure()
        return output
    finally:
        try:
            if snapshot.returncode is None:
                snapshot.kill()
                snapshot.wait(timeout=settings.cleanup_timeout)
        finally:
            close_child_streams(snapshot)


def group_has_live_descendants(pid, deadline, settings, *, interruptible=True):
    output = process_snapshot(deadline, settings, interruptible=interruptible)
    if not output.endswith(b"\n"):
        raise ChildFailure()
    group = str(pid).encode("ascii")
    anchor = False
    live = False
    for row in output.splitlines():
        member, member_group, state = row.split()
        if not member.isdigit() or not member_group.isdigit():
            raise ChildFailure()
        if member_group == group:
            if member == group:
                anchor = True
            elif not state.startswith(b"Z"):
                live = True
    if not anchor:
        raise ChildFailure()
    return live


def stop_child_group(child, settings):
    deadline = time.monotonic() + settings.cleanup_timeout
    while True:
        terminal_before_snapshot = observe_child_exit(child) is not None
        descendants = group_has_live_descendants(child.pid, deadline, settings, interruptible=False)
        terminal = observe_child_exit(child) is not None
        if terminal_before_snapshot and terminal and not descendants:
            child.wait()
            return
        remaining(deadline, interruptible=False)
        if terminal and not descendants:
            # The leader could have forked after the snapshot. Inspect again after observing its exit.
            continue
        # The leader is still owned, but the live members may exit during signal delivery.
        with suppress(ProcessLookupError, PermissionError):
            os.killpg(child.pid, signal.SIGKILL)
        time.sleep(min(remaining(deadline, interruptible=False), settings.child_poll_interval))


def close_stream(watcher, stream):
    watcher.unregister(stream)
    stream.close()


def close_child_streams(child):
    for stream in (child.stdin, child.stdout, child.stderr):
        if stream is not None:
            with suppress(OSError):
                stream.close()


def child_pipes(child, payload, stdout_limit, deadline, settings, *, interruptible=True):
    written = 0
    received = {"stdout": 0, "stderr": 0}
    limits = {"stdout": stdout_limit or settings.max_diagnostic_bytes, "stderr": settings.max_diagnostic_bytes}
    result = bytearray()
    with selectors.DefaultSelector() as watcher:
        for name in received:
            stream = getattr(child, name)
            os.set_blocking(stream.fileno(), False)
            watcher.register(stream, selectors.EVENT_READ, name)
        if child.stdin is not None:
            os.set_blocking(child.stdin.fileno(), False)
            watcher.register(child.stdin, selectors.EVENT_WRITE, "stdin")

        while watcher.get_map():
            wait = min(remaining(deadline, interruptible=interruptible), settings.select_interval)
            for key, _ in watcher.select(wait):
                stream, name = key.fileobj, key.data
                if name == "stdin":
                    try:
                        written += os.write(key.fd, payload[written:written + settings.chunk_bytes])
                    except BlockingIOError:
                        continue
                    except BrokenPipeError:
                        close_stream(watcher, stream)
                        continue
                    if written == len(payload):
                        close_stream(watcher, stream)
                    continue

                available = limits[name] - received[name]
                try:
                    block = os.read(key.fd, min(settings.chunk_bytes, available + 1))
                except BlockingIOError:
                    continue
                if not block:
                    close_stream(watcher, stream)
                    continue
                if len(block) > available:
                    raise ChildFailure()
                received[name] += len(block)
                if name == "stdout" and stdout_limit:
                    result.extend(block)
    return written, bytes(result)


def bounded_child(command, env, timeout, settings, *, payload=b"", stdout_limit=0, cwd=None):
    global unresolved_child
    if unresolved_child is not None:
        raise ChildCleanupUnresolved()
    deadline = time.monotonic() + timeout
    remaining(deadline)
    if (not hasattr(os, "waitid") or not hasattr(os, "WNOWAIT") or
            signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL):
        raise ChildFailure()
    # Reinstall the default with fresh sigaction flags, clearing any inherited SA_NOCLDWAIT.
    signal.signal(signal.SIGCHLD, signal.SIG_DFL)
    # The child leads a process group of its own, which stop_child_group drains, and stays in this process's
    # session, which the supervisor drains once this process has exited.
    child = subprocess.Popen(
        command,
        env=env,
        cwd=cwd,
        stdin=subprocess.PIPE if payload else subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        bufsize=0,
        process_group=0,
    )
    try:
        written, output = child_pipes(child, memoryview(payload), stdout_limit, deadline, settings)
        await_child_exit(child, deadline, settings)
        if group_has_live_descendants(child.pid, deadline, settings):
            raise ChildFailure()
        remaining(deadline)
        status = child.wait()
        remaining(deadline)
        if status == 0 and written != len(payload):
            raise ChildFailure()
        return status, output
    finally:
        try:
            if child.returncode is None:
                try:
                    stop_child_group(child, settings)
                except (ChildFailure, OSError, ValueError, subprocess.TimeoutExpired):
                    raise ChildCleanupUnresolved() from None
        finally:
            if child.returncode is None:
                unresolved_child = child
            close_child_streams(child)


def native_inventory(root, root_fd, node, settings):
    node = Path(node).resolve(strict=True)
    helper = Path(__file__).resolve().with_name("release-app-localization-corpus.mjs")
    identity = os.fstat(root_fd)
    status, output = bounded_child(
        [str(node), "--input-type=module", "--eval", NATIVE_WORKER, "--",
         str(helper), str(root), str(identity.st_dev), str(identity.st_ino)],
        {},
        settings.generator_timeout,
        settings,
        stdout_limit=settings.max_manifest_bytes,
    )
    if status:
        raise ChildFailure()
    return read_inventory(output, settings)


def ur_configurations(root_fd, settings):
    """Each build of ur a release makes, read from its Makefile through the pinned root: GOOS, GOARCH and tags. The
    Makefile's two go builds must be the ones this scan lists (MAKEFILE_BUILD): GO_BUILD_ENVIRONMENT with the target's
    GOOS and GOARCH, no tags for TARGETS and UR_ENGINE_TAGS alone for ENGINE_TARGETS."""
    makefile = read_corpus_file(root_fd, UR_MAKEFILE, settings.max_file_bytes).decode("utf-8")
    lines = {}
    for name, value in MAKEFILE_TARGETS.findall(makefile):
        if name in lines:
            raise InvalidCorpus()
        lines[name] = value.split()
    if lines.keys() != {"TARGETS", "ENGINE_TARGETS"} or not all(lines.values()):
        raise InvalidCorpus()
    builds = MAKEFILE_BUILD.findall(makefile)
    if len(builds) != 2 or makefile.count("$(GO) build") != 2 or {name for name, _, _ in builds} != lines.keys():
        raise InvalidCorpus()
    for name, assignments, flags in builds:
        environment = dict(assignment.partition("=")[::2] for assignment in assignments.split())
        if environment != {**GO_BUILD_ENVIRONMENT, "GOOS": "$$os", "GOARCH": "$$arch"}:
            raise InvalidCorpus()
        flags = flags.split()
        tag_flags = [index for index, flag in enumerate(flags) if flag.lstrip("-").startswith("tags")]
        tags = [flags[index + 1] for index in tag_flags if flags[index] == "-tags" and index + 1 < len(flags)]
        if len(tag_flags) != len(tags) or tags != ([] if name == "TARGETS" else [UR_ENGINE_TAGS]):
            raise InvalidCorpus()
    configurations = []
    for name, tags in (("TARGETS", ""), ("ENGINE_TARGETS", UR_ENGINE_TAGS)):
        for target in lines[name]:
            if not GO_TARGET.fullmatch(target):
                raise InvalidCorpus()
            goos, goarch = target.split("/")
            configurations.append((goos, goarch, tags))
    return configurations


def go_list_packages(output):
    """go list -json's packages, one object after another, each with only the fields GO_LIST_FIELDS names."""
    text = output.decode("utf-8")
    decoder = json.JSONDecoder(object_pairs_hook=unique_object, parse_constant=invalid_constant)
    fields = set(GO_LIST_FIELDS.split(","))
    packages = []
    at = 0
    while True:
        while at < len(text) and text[at] in " \t\r\n":
            at += 1
        if at == len(text):
            return packages
        package, at = decoder.raw_decode(text, at)
        if not isinstance(package, dict) or not package.keys() <= fields:
            raise InvalidCorpus()
        if not isinstance(package.get("Dir"), str) or not os.path.isabs(package["Dir"]):
            raise InvalidCorpus()
        for field in fields - {"Dir"}:
            names = package.get(field, [])
            if not isinstance(names, list) or not all(isinstance(name, str) and name for name in names):
                raise InvalidCorpus()
        packages.append(package)


def embedded_format(path, data):
    """How an embedded file's strings are read: as JSON where it is a .json file, else as lines of text, or, where
    it is not UTF-8, as binary."""
    if path.endswith(".json"):
        return "json"
    try:
        data.decode("utf-8")
    except UnicodeDecodeError:
        return "binary"
    return "text"


def ur_inventory(root, root_fd, go, settings):
    """The inventory of what ur is built from under the sidecar repo at root: each Go file and embedded file of every
    package go list names for a release build of ur or ur-engine (ur_configurations), with go list in the Makefile's
    build environment and this process's GO_ENVIRONMENT. A run that does not list ur's own package fails, so a tree
    the root does not hold cannot pass with nothing scanned."""
    go = Path(go).resolve(strict=True)
    package_dir = root / UR_PACKAGE
    environment = {name: os.environ[name] for name in GO_ENVIRONMENT if name in os.environ}
    # each path under root, "go" for a compiled file, None for an embedded one
    formats = {}
    for goos, goarch, tags in ur_configurations(root_fd, settings):
        listed = False
        status, output = bounded_child(
            [str(go), "list", "-deps", "-json=" + GO_LIST_FIELDS, *(["-tags", tags] if tags else []), "."],
            {**environment, **GO_BUILD_ENVIRONMENT, "GOOS": goos, "GOARCH": goarch},
            settings.go_list_timeout,
            settings,
            stdout_limit=settings.max_go_list_bytes,
            cwd=str(package_dir),
        )
        if status:
            raise ChildFailure()
        for package in go_list_packages(output):
            directory = Path(os.path.normpath(package["Dir"]))
            listed = listed or directory == package_dir
            if not directory.is_relative_to(root):
                continue
            prefix = directory.relative_to(root)
            for field in ("GoFiles", "CgoFiles", "EmbedFiles"):
                for name in package.get(field, []):
                    # checked before anything is read, so no name go list prints reaches past the root
                    path = name if prefix == Path(".") else prefix.as_posix() + "/" + name
                    if not inventory_path_allowed(path):
                        raise InvalidCorpus()
                    if field == "EmbedFiles":
                        formats.setdefault(path, None)
                    else:
                        formats[path] = "go"
        if not listed:
            raise InvalidCorpus()
    files = []
    for path in sorted(formats):
        data = read_corpus_file(root_fd, path, settings.max_file_bytes)
        files.append({"path": path, "format": formats[path] or embedded_format(path, data),
                      "sha256": hashlib.sha256(data).hexdigest()})
    return read_inventory(json.dumps({"schema": 1, "files": files}).encode(), settings)


def run_matcher(matcher, wire, settings):
    env = {REGISTRY_ENV: os.environ[REGISTRY_ENV]} if REGISTRY_ENV in os.environ else {}
    status, _ = bounded_child([str(matcher), *MATCHER_WORDS], env, settings.matcher_timeout, settings, payload=wire)
    return status


def fail(message):
    print(message, file=sys.stderr)
    return 1


USAGE = ("usage: release-disclosure-corpus.py [--native-localizations] <absolute-root> <absolute-matcher> "
         "[<absolute-node>]\n       release-disclosure-corpus.py --ur-sources <absolute-sidecar-root> "
         "<absolute-matcher> <absolute-go>")
# The producers a scan's first argument names, each taking one more path, the program it runs.
PRODUCERS = ("--native-localizations", "--ur-sources")


def main(args, inventory, settings=None):
    if settings is None:
        settings = default_settings()
    producer = args[0] if args[:1] and args[0] in PRODUCERS else None
    paths = args[1:] if producer else args
    if len(paths) != (2 if producer is None else 3) or not all(Path(arg).is_absolute() for arg in paths):
        print(USAGE, file=sys.stderr)
        return 64

    root_fd = None
    try:
        root = Path(paths[0])
        root_fd = open_corpus_root(root)
        matcher = Path(paths[1]).resolve(strict=True)
        if producer == "--native-localizations":
            try:
                files = native_inventory(root, root_fd, paths[2], settings)
            except (ChildFailure, InvalidCorpus, OSError, ValueError, RuntimeError, subprocess.TimeoutExpired):
                return fail(GENERATOR_ERROR)
        elif producer == "--ur-sources":
            try:
                files = ur_inventory(root, root_fd, paths[2], settings)
            except (ChildFailure, InvalidCorpus, OSError, ValueError, LookupError, RuntimeError,
                    subprocess.TimeoutExpired):
                return fail(UR_SOURCES_ERROR)
        else:
            files = read_inventory(read_manifest_input(inventory, settings), settings)
        require_same_root(root, root_fd)
        wire = corpus_wire(root_fd, files, settings)
        try:
            status = run_matcher(matcher, wire, settings)
        except (ChildFailure, OSError, ValueError, subprocess.TimeoutExpired):
            return fail(MATCHER_ERROR)
        if status == 0:
            require_same_root(root, root_fd)
            return 0
    except ChildCleanupUnresolved:
        return fail(CLEANUP_ERROR)
    except (InvalidCorpus, OSError, ValueError, LookupError, ET.ParseError, RuntimeError):
        return fail(CORPUS_ERROR)
    finally:
        if root_fd is not None:
            os.close(root_fd)

    if status == MATCH:
        return fail("Production release disclosure corpus contains staging-only text.")
    if status == INVALID_REGISTRY:
        return fail("Production release disclosure registry is invalid or unavailable.")
    return fail(MATCHER_ERROR)


def interrupt(_signum, _frame):
    global interrupted
    interrupted = True


if __name__ == "__main__":
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, interrupt)
    sys.exit(main(sys.argv[1:], sys.stdin.buffer))
