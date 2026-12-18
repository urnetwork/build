# SPDX-License-Identifier: MPL-2.0
"""Offline release metadata and key rotation for ur-sign-release and ur-promote (§45.7).

The build measures artifacts. The offline holders date the exact statement
they sign. Promotion never changes a signed byte. A refresh uses those same
artifact digests and sizes and needs a new pair of signatures.
"""

import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


class ReleaseSettings:
    """Limits and dates shared with ur update and install.sh."""

    lifetime = dt.timedelta(days=60)
    refresh = dt.timedelta(days=30)
    statement_bytes = 64 * 1024
    sums_bytes = 1024 * 1024
    signature_bytes = 16 * 1024
    keys_bytes = 64 * 1024


def require(ok, message):
    if not ok:
        raise ValueError(message)


def bounded(path, limit):
    with path.open("rb") as f:
        data = f.read(limit + 1)
    require(0 < len(data) <= limit, f"{path} empty or exceeds {limit} bytes")
    return data


def unique(pairs):
    obj = dict(pairs)
    require(len(obj) == len(pairs), "duplicate field")
    return obj


def write_json(path, obj):
    path.write_text(json.dumps(obj, indent=2) + "\n")


def date(value):
    require(re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", value), "expected a UTC date")
    return dt.datetime.strptime(value, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=dt.timezone.utc)


def statement(path, sums):
    data = bounded(path, ReleaseSettings.statement_bytes)
    release = json.loads(data, object_pairs_hook=unique)
    files = {}
    for line in bounded(sums, ReleaseSettings.sums_bytes).decode().splitlines():
        match = re.fullmatch(r"([a-f0-9]{64})  ([A-Za-z0-9][A-Za-z0-9._+-]*)", line)
        require(match and match[2] not in files, "invalid or repeated SHA256SUMS entry")
        files[match[2]] = match[1]
    require(files.pop("ur-release.json") == hashlib.sha256(data).hexdigest(), "ur-release.json digest differs")
    require(re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+-[0-9]+", release["version"]), "bad release version")
    require(sorted(files) == sorted(release["artifacts"]) == sorted(release["sizes"]), "artifact lists differ")
    require(all(type(n) is int and 0 < n < 2**63 for n in release["sizes"].values()), "bad artifact size")
    return release, files


def prepare(source, target):
    """Only the unsigned statement line changes. Every other line must still match the holders' copy."""
    release, files = statement(source / "ur-release.json", source / "SHA256SUMS")
    signed = dt.datetime.now(dt.timezone.utc)
    release["signed"] = signed.strftime("%Y-%m-%dT%H:%M:%SZ")
    release["expires"] = (signed + ReleaseSettings.lifetime).strftime("%Y-%m-%dT%H:%M:%SZ")
    path = target / "ur-release.json"
    write_json(path, release)
    files[path.name] = hashlib.sha256(bounded(path, ReleaseSettings.statement_bytes)).hexdigest()
    (target / "SHA256SUMS").write_text("".join(f"{files[name]}  {name}\n" for name in sorted(files)))


def check(source, public, version):
    """Reject a stale replay or a different set of artifacts under an existing version."""
    release, files = statement(source / "ur-release.json", source / "SHA256SUMS")
    require(release["version"] == version, "wrong version")
    signed = date(release["signed"])
    require(date(release["expires"]) == signed + ReleaseSettings.lifetime, "invalid lifetime")
    require(signed <= dt.datetime.now(dt.timezone.utc) < signed + ReleaseSettings.refresh,
            "a fresh signing is needed after 30 days")
    if (public / "latest.json").exists():
        old = json.loads((public / "latest.json").read_bytes(), object_pairs_hook=unique)
        if "signed" in old:
            require(signed >= date(old["signed"]), "signing date would move backward")
        if old["version"] == version:
            original, previous = statement(public / "latest.json", public / version / "SHA256SUMS")
            require(files == previous and original["sizes"] == release["sizes"], "release changed during refresh")
            require(signed > date(original["signed"]), "a refresh needs a newer signing")


def refresh(public, target):
    """Stage the newest release for the offline holders, leaving the public tree untouched."""
    latest = public / "latest.json"
    version = json.loads(latest.read_bytes())["version"]
    require(re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+-[0-9]+", version), "bad release version")
    sums = public / version / "SHA256SUMS"
    release, _ = statement(latest, sums)
    require(dt.datetime.now(dt.timezone.utc) >= date(release["signed"]) + ReleaseSettings.refresh,
            "the next signing is not due yet")
    target.mkdir()
    (target / "ur-release.json").write_bytes(latest.read_bytes())
    (target / "SHA256SUMS").write_bytes(sums.read_bytes())
    for name in ("uninstall.sh", "uninstall.ps1"):
        (target / name).write_bytes((public.parent / name).read_bytes())
    print(f"Carry {target} to the holders, compare against release {version}, sign it and promote {version} again.")


def run(*args, data=None):
    return subprocess.run(args, check=True, input=data, stdout=subprocess.PIPE).stdout.decode()


def key_lines(rsa, mldsa):
    return {"rsa": " ".join(rsa.split()[:2]), "mldsa": " ".join(mldsa.split()[:2])}


def body(number, keys):
    """The exact domain-separated bytes reconstructed by cli/cmd_update_keys.go."""
    return f"ur-release-keys {number}\n{keys['rsa']}\n{keys['mldsa']}\n".encode()


def verify_rotation(number, entry, previous, current, work, signer):
    require(entry["n"] == number and all(entry[k] == current[k] for k in current), "wrong key pair")
    message = body(number, current)
    (work / "body").write_bytes(message)
    for prefix, pair in (("previous_", previous), ("", current)):
        (work / "rsa").write_text(pair["rsa"] + "\n")
        require(pair["rsa"].startswith("ssh-rsa ") and
                run("ssh-keygen", "-l", "-f", work / "rsa").split()[0] == "4096", "expected RSA-4096")
        (work / "allowed").write_text('ur-release namespaces="ur-release" ' + pair["rsa"] + "\n")
        (work / "mldsa").write_text(pair["mldsa"] + "\n")
        (work / "body.sig").write_text(entry["signatures"][prefix + "rsa"])
        (work / "body.mldsa").write_text(entry["signatures"][prefix + "mldsa"])
        run("ssh-keygen", "-Y", "verify", "-f", work / "allowed", "-I", "ur-release", "-n",
            "ur-release", "-s", work / "body.sig", data=message)
        run(signer, "verify", work / "mldsa", work / "body", work / "body.mldsa")


def rotate(number, old_rsa, old_ml, rsa, ml, output):
    """The private halves are used only here on the offline signing machine."""
    signer = os.environ.get("UR_SIGN") or "ur-sign"
    number = int(number)
    require(number >= 2, "the first key change is pair 2")

    def public(r, m):
        return key_lines(run("ssh-keygen", "-y", "-f", r), run(signer, "public", m))

    previous = public(old_rsa, old_ml)
    current = public(rsa, ml)
    require(previous != current, "unchanged release keys")
    signatures = {}
    entry = {"n": number, **current, "signatures": signatures}
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        (work / "body").write_bytes(body(number, current))
        for prefix, r, m in (("previous_", old_rsa, old_ml), ("", rsa, ml)):
            path = work / (prefix + "message")
            path.write_bytes(body(number, current))
            run("ssh-keygen", "-Y", "sign", "-f", r, "-n", "ur-release", path)
            run(signer, "sign", m, path, path.with_suffix(".mldsa"))
            signatures[prefix + "rsa"] = path.with_suffix(".sig").read_text()
            signatures[prefix + "mldsa"] = path.with_suffix(".mldsa").read_text()
        verify_rotation(number, entry, previous, current, work, signer)
    with (Path(output) / f"release-keys-{number}.json").open("x") as f:
        json.dump(entry, f, indent=2)
        f.write("\n")


def rotation(source, public, rsa, ml, signer):
    """Anchor the previous pair in the existing promotion, never in a supplied key statement."""
    current = key_lines(rsa.read_text(), ml.read_text())
    prior_rsa = public.parent / "release-key.pub"
    prior_ml = public.parent / "release-key.mldsa"
    if not prior_rsa.exists() and not prior_ml.exists():
        require(not (public / "latest.json").exists(), "missing published keys")
        return
    previous = key_lines(prior_rsa.read_text(), prior_ml.read_text())
    if previous == current:
        return
    keys = public / "keys"
    number = 2
    while (keys / f"release-keys-{number}.json").exists():
        number += 1
    name = f"release-keys-{number}.json"
    entry = json.loads(bounded(source / name, ReleaseSettings.keys_bytes), object_pairs_hook=unique)
    with tempfile.TemporaryDirectory() as tmp:
        verify_rotation(number, entry, previous, current, Path(tmp), signer)
    print(name)


if __name__ == "__main__":
    command, *args = sys.argv[1:]
    try:
        if command == "rotate":
            rotate(*args)
        elif command == "check":
            check(Path(args[0]), Path(args[1]), args[2])
        elif command == "rotation":
            rotation(*(Path(p) for p in args[:4]), args[4])
        else:
            {"prepare": prepare, "refresh": refresh}[command](*map(Path, args))
    except (KeyError, TypeError, ValueError, OSError, subprocess.CalledProcessError) as exc:
        sys.exit(f"ur release {command}: {exc}")
