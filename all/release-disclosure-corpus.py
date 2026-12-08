#!/usr/bin/env python3
"""Verify a release producer's explicit file inventory and stream its strings to a matcher."""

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


FORMATS = {"android-xml", "apple-strings", "gettext", "json", "text", "xml"}
MAX_MANIFEST_BYTES = 1024 * 1024
MAX_FILES = 4096
MAX_FILE_BYTES = 32 * 1024 * 1024
MAX_FILE_DECODED_BYTES = 32 * 1024 * 1024
MAX_CORPUS_BYTES = 256 * 1024 * 1024
MAX_WIRE_BYTES = 256 * 1024 * 1024
CHUNK_BYTES = 64 * 1024
MAX_DIAGNOSTIC_BYTES = 64 * 1024
MAX_PROCESS_SNAPSHOT_BYTES = 4 * 1024 * 1024
MANIFEST_TIMEOUT = 15
GENERATOR_TIMEOUT = 120
MATCHER_TIMEOUT = 60
CLEANUP_TIMEOUT = 2
CHILD_POLL_INTERVAL = 0.025
DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
REGISTRY_ENV = "UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE"
CORPUS_ERROR = "Production release disclosure corpus is invalid or unavailable."
GENERATOR_ERROR = "Production app localization inventory is invalid or unavailable."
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
ANDROID_WHITESPACE = frozenset("\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004"
                               "\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff")
RESOURCE_VALUE_TAGS = {"string", "item", "value"}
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


def read_inventory(data):
    if len(data) > MAX_MANIFEST_BYTES:
        raise InvalidCorpus()
    manifest = json.loads(data.decode("utf-8"), object_pairs_hook=unique_object, parse_constant=invalid_constant)
    if not isinstance(manifest, dict) or manifest.keys() != {"schema", "files"}:
        raise InvalidCorpus()
    if type(manifest["schema"]) is not int or manifest["schema"] != 1:
        raise InvalidCorpus()
    files = manifest["files"]
    if not isinstance(files, list) or not 0 < len(files) <= MAX_FILES:
        raise InvalidCorpus()

    seen = set()
    for entry in files:
        if not isinstance(entry, dict) or entry.keys() != {"path", "format", "sha256"}:
            raise InvalidCorpus()
        path, format_name, digest = entry["path"], entry["format"], entry["sha256"]
        if not all(isinstance(value, str) for value in (path, format_name, digest)):
            raise InvalidCorpus()
        if "\\" in path or "\x00" in path or any(part in ("", ".", "..") for part in path.split("/")):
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


def decoded_strings(data, format_name):
    text = data.decode("utf-8")
    if format_name == "android-xml":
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


def corpus_wire(root_fd, files):
    wire = bytearray()
    raw_total = 0
    decoded_total = 0
    for entry in files:
        path = entry["path"]
        data = read_corpus_file(root_fd, path, min(MAX_FILE_BYTES, MAX_CORPUS_BYTES - raw_total))
        raw_total += len(data)
        if hashlib.sha256(data).hexdigest() != entry["sha256"]:
            raise InvalidCorpus()
        decoded_file = 0
        for value in itertools.chain((path,), decoded_strings(data, entry["format"])):
            decoded_size = len(value.encode("utf-8"))
            decoded_file += decoded_size
            decoded_total += decoded_size
            if decoded_file > MAX_FILE_DECODED_BYTES or decoded_total > MAX_CORPUS_BYTES:
                raise InvalidCorpus()
            record = json.dumps(value, ensure_ascii=False).encode("utf-8")
            if len(record) + 1 > MAX_WIRE_BYTES - len(wire):
                raise InvalidCorpus()
            wire.extend(record)
            wire.append(10)
    return wire


def remaining(deadline, *, interruptible=True):
    duration = deadline - time.monotonic()
    if (interruptible and interrupted) or duration <= 0:
        raise ChildFailure()
    return duration


def read_manifest_input(inventory):
    deadline = time.monotonic() + MANIFEST_TIMEOUT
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
                if not watcher.select(min(remaining(deadline), 0.25)):
                    continue
                available = MAX_MANIFEST_BYTES - len(data)
                try:
                    block = os.read(descriptor, min(CHUNK_BYTES, available + 1))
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


def await_child_exit(child, deadline):
    while observe_child_exit(child) is None:
        time.sleep(min(remaining(deadline), CHILD_POLL_INTERVAL))


def process_snapshot(deadline, *, interruptible):
    remaining(deadline, interruptible=interruptible)
    snapshot = subprocess.Popen(
        ["/bin/ps", "-axo", "pid=,pgid=,stat="],
        env={"LC_ALL": "C"}, stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0,
    )
    try:
        _, output = child_pipes(
            snapshot, b"", MAX_PROCESS_SNAPSHOT_BYTES, deadline, interruptible=interruptible,
        )
        if snapshot.wait(timeout=remaining(deadline, interruptible=interruptible)):
            raise ChildFailure()
        return output
    finally:
        try:
            if snapshot.returncode is None:
                snapshot.kill()
                snapshot.wait(timeout=CLEANUP_TIMEOUT)
        finally:
            close_child_streams(snapshot)


def group_has_live_descendants(pid, deadline, *, interruptible=True):
    output = process_snapshot(deadline, interruptible=interruptible)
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


def stop_child_group(child):
    deadline = time.monotonic() + CLEANUP_TIMEOUT
    while True:
        terminal_before_snapshot = observe_child_exit(child) is not None
        descendants = group_has_live_descendants(child.pid, deadline, interruptible=False)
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
        time.sleep(min(remaining(deadline, interruptible=False), CHILD_POLL_INTERVAL))


def close_stream(watcher, stream):
    watcher.unregister(stream)
    stream.close()


def close_child_streams(child):
    for stream in (child.stdin, child.stdout, child.stderr):
        if stream is not None:
            with suppress(OSError):
                stream.close()


def child_pipes(child, payload, stdout_limit, deadline, *, interruptible=True):
    written = 0
    received = {"stdout": 0, "stderr": 0}
    limits = {"stdout": stdout_limit or MAX_DIAGNOSTIC_BYTES, "stderr": MAX_DIAGNOSTIC_BYTES}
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
            for key, _ in watcher.select(min(remaining(deadline, interruptible=interruptible), 0.25)):
                stream, name = key.fileobj, key.data
                if name == "stdin":
                    try:
                        written += os.write(key.fd, payload[written:written + CHUNK_BYTES])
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
                    block = os.read(key.fd, min(CHUNK_BYTES, available + 1))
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


def bounded_child(command, env, timeout, *, payload=b"", stdout_limit=0):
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
    child = subprocess.Popen(
        command,
        env=env,
        stdin=subprocess.PIPE if payload else subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        bufsize=0,
        start_new_session=True,
    )
    try:
        written, output = child_pipes(child, memoryview(payload), stdout_limit, deadline)
        await_child_exit(child, deadline)
        if group_has_live_descendants(child.pid, deadline):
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
                    stop_child_group(child)
                except (ChildFailure, OSError, ValueError, subprocess.TimeoutExpired):
                    raise ChildCleanupUnresolved() from None
        finally:
            if child.returncode is None:
                unresolved_child = child
            close_child_streams(child)


def native_inventory(root, root_fd, node):
    node = Path(node).resolve(strict=True)
    helper = Path(__file__).resolve().with_name("release-app-localization-corpus.mjs")
    identity = os.fstat(root_fd)
    status, output = bounded_child(
        [str(node), "--input-type=module", "--eval", NATIVE_WORKER, "--",
         str(helper), str(root), str(identity.st_dev), str(identity.st_ino)],
        {},
        GENERATOR_TIMEOUT,
        stdout_limit=MAX_MANIFEST_BYTES,
    )
    if status:
        raise ChildFailure()
    return read_inventory(output)


def run_matcher(matcher, wire):
    env = {REGISTRY_ENV: os.environ[REGISTRY_ENV]} if REGISTRY_ENV in os.environ else {}
    status, _ = bounded_child([str(matcher), "scan-corpus"], env, MATCHER_TIMEOUT, payload=wire)
    return status


def fail(message):
    print(message, file=sys.stderr)
    return 1


def main(args, inventory):
    native = args[:1] == ["--native-localizations"]
    paths = args[1:] if native else args
    if len(paths) != (3 if native else 2) or not all(Path(arg).is_absolute() for arg in paths):
        print("usage: release-disclosure-corpus.py [--native-localizations] <absolute-root> <absolute-matcher> [<absolute-node>]", file=sys.stderr)
        return 64

    root_fd = None
    try:
        root = Path(paths[0])
        root_fd = open_corpus_root(root)
        matcher = Path(paths[1]).resolve(strict=True)
        if native:
            try:
                files = native_inventory(root, root_fd, paths[2])
            except (ChildFailure, InvalidCorpus, OSError, ValueError, RuntimeError, subprocess.TimeoutExpired):
                return fail(GENERATOR_ERROR)
        else:
            files = read_inventory(read_manifest_input(inventory))
        require_same_root(root, root_fd)
        wire = corpus_wire(root_fd, files)
        try:
            status = run_matcher(matcher, wire)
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
