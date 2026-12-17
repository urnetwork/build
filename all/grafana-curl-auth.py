#!/usr/bin/env python3
"""Print a curl config that signs in to Grafana as its administrator.

The rollout's validator-idle gate (deploy-rollout.zsh) pipes this into
`curl --config -`, so the vault's Grafana administrator password reaches no
process argument and no shell variable. The arguments are the candidate vault
files in the server's lookup order (the vault root, its environment
directory, then all/); the first one present is read. Only
grafana.admin_password is used: the credential the release preflight and
`bringyourctl grafana` use. The output is one line,

    header = "Authorization: Basic <base64 of admin:password>"

and with --check nothing is printed. A missing or unreadable file, or a value
outside the plain, single-quoted and double-quoted one-line forms read here,
exits 1 without output. Nothing else from the file is ever printed.
"""

import base64
import json
import os
import re
import stat
import sys

MAX_BYTES = 1 << 20
TOP_KEY = re.compile(r"grafana:\s*(#.*)?")
CHILD_KEY = re.compile(r"admin_password:(?:\s+(.*))?")
PLAIN_REFUSED_START = tuple("|>&*!%@`{[,#'\"")


def double_quoted(text):
    """A double-quoted scalar whose escapes JSON shares, else None."""
    index = 1
    while index < len(text):
        if text[index] == "\\":
            index += 2
            continue
        if text[index] == '"':
            break
        index += 1
    else:
        return None
    rest = text[index + 1:].strip()
    if rest and not rest.startswith("#"):
        return None
    try:
        value = json.loads(text[:index + 1])
    except ValueError:
        return None
    return value if isinstance(value, str) else None


def single_quoted(text):
    """A single-quoted scalar, where '' stands for one quote, else None."""
    value = []
    index = 1
    while index < len(text):
        if text[index] == "'":
            if text[index + 1:index + 2] == "'":
                value.append("'")
                index += 2
                continue
            break
        value.append(text[index])
        index += 1
    else:
        return None
    rest = text[index + 1:].strip()
    if rest and not rest.startswith("#"):
        return None
    return "".join(value)


def scalar(text):
    """The value of a one-line YAML scalar, or None outside the forms read here."""
    text = text.strip()
    if text.startswith('"'):
        return double_quoted(text)
    if text.startswith("'"):
        return single_quoted(text)
    value = re.split(r"\s#", text, maxsplit=1)[0].strip()
    if (not value or value.startswith(PLAIN_REFUSED_START)
            or value in ("-", "?", ":", "~", "null", "Null", "NULL")
            or value.startswith(("- ", "? ", ": "))
            or ": " in value or value.endswith(":")):
        return None
    return value


def admin_password(text):
    """grafana.admin_password from a block-mapping YAML document, else None."""
    found = []
    in_grafana = False
    child_indent = None
    for raw in text.splitlines():
        line = raw.rstrip()
        body = line.lstrip(" ")
        if not body or body.startswith("#"):
            continue
        if body.startswith("\t"):
            return None
        indent = len(line) - len(body)
        if indent == 0:
            in_grafana = TOP_KEY.fullmatch(body) is not None
            child_indent = None
            continue
        if not in_grafana:
            continue
        if child_indent is None:
            child_indent = indent
        elif indent < child_indent:
            return None
        if indent != child_indent:
            continue
        match = CHILD_KEY.fullmatch(body)
        if match:
            found.append(scalar(match.group(1) or ""))
    if len(found) != 1:
        return None
    return found[0]


def read_password(paths):
    for path in paths:
        try:
            info = os.stat(path)
        except FileNotFoundError:
            continue
        if not stat.S_ISREG(info.st_mode):
            return None
        with open(path, "rb") as handle:
            data = handle.read(MAX_BYTES + 1)
        if len(data) > MAX_BYTES:
            return None
        password = admin_password(data.decode("utf-8"))
        if not password or any(ord(c) < 0x20 or ord(c) == 0x7F for c in password):
            return None
        return password
    return None


def main(argv):
    check = bool(argv) and argv[0] == "--check"
    paths = argv[1:] if check else argv
    if not paths:
        return 64
    try:
        password = read_password(paths)
    except (OSError, UnicodeDecodeError):
        return 1
    if password is None:
        return 1
    if not check:
        token = base64.b64encode(("admin:" + password).encode("utf-8")).decode("ascii")
        sys.stdout.write('header = "Authorization: Basic %s"\n' % token)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
