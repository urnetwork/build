#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
# Run the pinned Sidecar image recipe twice and install matching verified image bytes locally.
# Standard output is one JSON record of the reproduced image and payload root.
# This unsigned record supplies material for release review and confers no trust.
# DISTRIBUTION is debian, the default, or ubuntu: AWS's enclave image is the same recipe on Ubuntu 24.04
# LTS, since AWS lists no Debian release for SEV-SNP (DESIGN-COMPUTE.md D-ENC-22; build/cloud/README.md).
set -eu

if [ "$#" -ne 6 ] && [ "$#" -ne 7 ] && [ "$#" -ne 8 ]; then
    echo 'usage: build.sh ABSOLUTE_SIDECAR_REPOSITORY SIDECAR_COMMIT ABSOLUTE_INPUT_DIRECTORY ABSOLUTE_OUTPUT_DIRECTORY IMAGE_VERSION ABSOLUTE_TOOL_DIRECTORY [DISTRIBUTION [cloud:gcp|cloud:aws]]' >&2
    exit 2
fi
case "${7:-debian}" in
    debian|ubuntu) ;;
    *) echo 'the distribution is debian or ubuntu' >&2; exit 2 ;;
esac
if [ "$#" -eq 8 ]; then
    case "$7:$8" in
        debian:cloud:gcp|ubuntu:cloud:aws) ;;
        *) echo 'invalid measured cloud and distribution' >&2; exit 2 ;;
    esac
fi
case "$6" in
    *:*) echo 'use one absolute tool directory' >&2; exit 2 ;;
    /*) ;;
    *) echo 'use one absolute tool directory' >&2; exit 2 ;;
esac
if ! test -d "$6"; then
    echo 'the approved tool directory is unavailable' >&2
    exit 2
fi

exec /usr/bin/env -i "PATH=$6:/usr/bin:/bin:/usr/sbin:/sbin" LC_ALL=C \
    python3 -I -S -B - "$1" "$2" "$3" "$4" "$5" "$6" "${TMPDIR:-/tmp}" "${7:-debian}" "${8-}" <<'PY'
import filecmp
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import stat
import subprocess
import sys
import tempfile


IMAGE_NAME = "ur-enclave.raw"
INPUT_NAMES = (
    "artifacts.sha256", "ur", "rust-toolchain.tar", "jj.tar.gz", "template-tools.tar",
    "linux-image-ur-enclave.deb", "guest.packages.lock", "container.packages.lock",
)
TOOL_ENV = {"PATH": os.environ["PATH"], "LC_ALL": "C"}
GIT_OPTIONS = ("--no-lazy-fetch", "--no-replace-objects")
GIT_ENV = dict(TOOL_ENV, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", GIT_TERMINAL_PROMPT="0")


def digest_file(path):
    digest = hashlib.sha256()
    with path.open("rb") as contents:
        for block in iter(lambda: contents.read(1024 * 1024), b""):
            digest.update(block)
    return digest.digest()


def fingerprint(directory):
    entries = {}
    for path in directory.rglob("*"):
        mode = path.lstat().st_mode
        if stat.S_ISDIR(mode):
            digest = None
        elif stat.S_ISREG(mode):
            digest = digest_file(path)
        else:
            raise ValueError("the staged build contains a nonregular entry")
        entries[path.relative_to(directory)] = (mode, digest)
    return entries


def approved_git(tool_directory):
    program = tool_directory / "git"
    if not program.is_file() or not os.access(program, os.X_OK):
        raise ValueError("the approved tool directory must supply an executable Git")
    program = program.resolve(strict=True)
    probe = subprocess.run([str(program), *GIT_OPTIONS, "--version"], env=GIT_ENV,
                           stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if probe.returncode:
        raise ValueError("the approved Git could not enable --no-lazy-fetch")
    return program


def extract_recipe(git_program, repository, commit, source, git_home):
    git_env = dict(GIT_ENV, HOME=str(git_home))

    def git(*args, stdout=subprocess.PIPE):
        return subprocess.run(
            [str(git_program), *GIT_OPTIONS, "-C", str(repository), *args],
            env=git_env, stdin=subprocess.DEVNULL, stdout=stdout, check=True,
        ).stdout

    resolved = git("rev-parse", "--verify", "--end-of-options", commit + "^{commit}").decode("ascii").strip()
    if resolved != commit:
        raise ValueError("use the full Sidecar commit ID")

    # A release commit has the root module, and the recipe with it, in its version folder (all/run.sh's go_mod_fork).
    folders = [name for name in git("ls-tree", "-dz", "--name-only", commit).decode("utf-8").split("\0")
               if name == "enclave" or re.fullmatch(r"v[0-9]+", name)
               and git("ls-tree", "-dz", "--name-only", commit + ":" + name, "enclave")]
    if len(folders) != 1:
        raise ValueError("the commit has the image recipe in " + (" and ".join(folders) or "no folder"))
    recipe_tree = commit + ":" + ("enclave" if folders == ["enclave"] else folders[0] + "/enclave") + "/"

    # Read the two required trees and their exact blobs, including modes. No checkout or archive filters apply.
    for subtree in ("image", "container"):
        tree = git("rev-parse", "--verify", "--end-of-options", recipe_tree + subtree).decode("ascii").strip()
        destination = source / "enclave" / subtree
        destination.mkdir(parents=True)
        for record in git("ls-tree", "-rz", tree).split(b"\0"):
            if not record:
                continue
            metadata, name = record.split(b"\t", 1)
            mode, kind, object_id = metadata.split()
            components = name.split(b"/")
            if kind != b"blob" or mode not in (b"100644", b"100755") or any(
                part in (b"", b".", b"..") for part in components
            ):
                raise ValueError("the recipe contains a path or mode outside the staged tree contract")
            path = destination.joinpath(*(os.fsdecode(part) for part in components))
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as contents:
                try:
                    git("cat-file", "blob", object_id.decode("ascii"), stdout=contents)
                except subprocess.CalledProcessError:
                    raise ValueError("cannot read a pinned recipe blob from local Git") from None
            path.chmod(int(mode, 8) & 0o777)


def snapshot_epoch(seed, distribution):
    recipe = seed / "source/enclave/image"
    if distribution == "ubuntu":
        recipe = recipe / "ubuntu"
    lines = (recipe / "snapshot.conf").read_text(encoding="utf-8").splitlines()
    epochs = [line.removeprefix("Environment=SOURCE_DATE_EPOCH=") for line in lines
              if line.startswith("Environment=SOURCE_DATE_EPOCH=")]
    if len(epochs) != 1 or not re.fullmatch(r"[1-9][0-9]*", epochs[0]):
        raise ValueError("missing or ambiguous snapshot build epoch")
    return int(epochs[0])


def build(leg, seed, expected, version, distribution, launch):
    leg.mkdir()
    snapshot = leg / "snapshot"
    shutil.copytree(seed, snapshot, symlinks=True)
    if fingerprint(snapshot) != expected:
        raise ValueError("the staged source or inputs changed before the " + leg.name + " build")

    home, scratch, runtime = (leg / name for name in ("home", "tmp", "runtime"))
    for directory in (home, scratch, runtime):
        directory.mkdir(mode=0o700)
    recipe_env = dict(TOOL_ENV, HOME=str(home), TMPDIR=str(scratch), XDG_RUNTIME_DIR=str(runtime),
                      XDG_CACHE_HOME=str(home / ".cache"), XDG_CONFIG_HOME=str(home / ".config"),
                      XDG_DATA_HOME=str(home / ".local/share"), XDG_STATE_HOME=str(home / ".local/state"))
    output = leg / "image"
    recipe = snapshot / "source/enclave/image/build.sh"
    # The Debian build passes no distribution, so the recipe runs exactly as it always has.
    arguments = [str(recipe), str(snapshot / "inputs"), str(output), version]
    if distribution != "debian" or launch:
        arguments.append(distribution)
    if launch:
        arguments.append(launch)
    result = subprocess.run(arguments,
                            cwd=leg, env=recipe_env, stdin=subprocess.DEVNULL, stdout=sys.stderr)
    if result.returncode:
        raise ValueError(leg.name + " enclave image build failed")
    if fingerprint(snapshot) != expected:
        raise ValueError("the staged source or inputs changed during the " + leg.name + " build")

    image = output / IMAGE_NAME
    if image.is_symlink() or not image.is_file() or not image.stat().st_size:
        raise ValueError(leg.name + " enclave image build produced no regular image")
    root = output / "ur-enclave.roothash"
    if root.is_symlink() or not root.is_file() or root.stat().st_size != 65:
        raise ValueError(leg.name + " enclave image build produced no verified payload root")
    encoded = root.read_bytes()
    if not re.fullmatch(rb"[0-9a-f]{64}\n", encoded):
        raise ValueError(leg.name + " enclave image build produced an invalid payload root")
    return image, digest_file(image), encoded[:-1].decode("ascii")


def install_image(image, expected_digest, output):
    output.mkdir(parents=True, exist_ok=True)
    descriptor, name = tempfile.mkstemp(prefix="." + IMAGE_NAME + ".", dir=output)
    temporary = Path(name)
    try:
        os.close(descriptor)
        shutil.copyfile(image, temporary, follow_symlinks=False)
        if digest_file(temporary) != expected_digest:
            raise ValueError("the verified enclave image changed before local installation")
        temporary.chmod(0o644)
        os.replace(temporary, output / IMAGE_NAME)
    finally:
        temporary.unlink(missing_ok=True)


def main():
    repository, commit, input_path, output_path, version, tool_directory, scratch_path, distribution, launch = sys.argv[1:]
    repository, input_path, output_path, tool_directory, scratch_path = map(
        Path, (repository, input_path, output_path, tool_directory, scratch_path)
    )
    if not all(path.is_absolute() for path in (repository, input_path, output_path, scratch_path)):
        raise ValueError("use absolute repository, input, output and temporary directories")
    git_program = approved_git(tool_directory)
    os.umask(0o022)
    with tempfile.TemporaryDirectory(prefix="ur-enclave-double.", dir=scratch_path.resolve(strict=True)) as name:
        work = Path(name)
        seed = work / "seed"
        inputs = seed / "inputs"
        inputs.mkdir(parents=True)
        git_home = work / "git-home"
        git_home.mkdir(mode=0o700)
        extract_recipe(git_program, repository, commit, seed / "source", git_home)
        for artifact in INPUT_NAMES:
            path = input_path / artifact
            if not path.is_file() or not path.stat().st_size:
                raise ValueError("missing or empty enclave image input " + artifact)
            staged = inputs / artifact
            shutil.copyfile(path, staged)
            staged.chmod(0o400)
        expected = fingerprint(seed)
        epoch = snapshot_epoch(seed, distribution)

        first, first_digest, first_root = build(work / "first", seed, expected, version, distribution, launch)
        second, second_digest, second_root = build(work / "second", seed, expected, version, distribution, launch)
        if (first.is_symlink() or second.is_symlink() or first_digest != second_digest
                or not filecmp.cmp(first, second, shallow=False)):
            raise ValueError("the two verified enclave images differ or cannot be compared")
        if first_root != second_root:
            raise ValueError("the two verified enclave payload roots differ")
        install_image(first, first_digest, output_path)
        print(json.dumps({
            "format": 1,
            "version": version,
            "sidecar_commit": commit,
            "distribution": distribution,
            "source_date_epoch": epoch,
            "sha256": first_digest.hex(),
            "payload_root_sha256": first_root,
        }, indent=2))


def interrupted(number, _frame):
    raise SystemExit(128 + number)


for termination in (signal.SIGHUP, signal.SIGTERM):
    signal.signal(termination, interrupted)
try:
    main()
except (OSError, ValueError, subprocess.CalledProcessError) as error:
    print("enclave build:", error, file=sys.stderr)
    raise SystemExit(1)
PY
