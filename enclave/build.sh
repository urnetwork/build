#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
# Run the pinned Sidecar image recipe twice. Only matching verified image bytes leave the scratch directory.
set -eu

if [ "$#" -ne 5 ]; then
    echo 'usage: build.sh ABSOLUTE_SIDECAR_REPOSITORY SIDECAR_COMMIT ABSOLUTE_INPUT_DIRECTORY ABSOLUTE_OUTPUT_DIRECTORY IMAGE_VERSION' >&2
    exit 2
fi
for directory in "$1" "$3" "$4"; do
    case "$directory" in
        /*) ;;
        *) echo 'use absolute repository, input and output directories' >&2; exit 2 ;;
    esac
done
sidecar=$1
commit=$2
input=$3
output=$4
version=$5

resolved=$(GIT_NO_LAZY_FETCH=1 git --no-replace-objects -C "$sidecar" rev-parse --verify --end-of-options "$commit^{commit}")
if [ "$resolved" != "$commit" ]; then
    echo 'use the full Sidecar commit ID' >&2
    exit 2
fi

scratch=$(CDPATH= cd -- "${TMPDIR:-/tmp}" && pwd -P)
work=$(mktemp -d "$scratch/ur-enclave-double.XXXXXXXX")
pending=
cleanup() {
    if [ -n "$pending" ]; then
        rm -f -- "$pending"
    fi
    rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

archive="$work/recipe.tar"
GIT_NO_LAZY_FETCH=1 git --no-replace-objects -C "$sidecar" archive --format=tar --output="$archive" "$commit" enclave/image enclave/container

# Both invocations use the same source commit and input bytes. The recipe verifies their existing manifest.
staged="$work/inputs"
mkdir "$staged"
for artifact in artifacts.sha256 ur pig rust-toolchain.tar linux-image-ur-enclave.deb guest.packages.lock container.packages.lock; do
    if ! test -f "$input/$artifact" || ! test -s "$input/$artifact"; then
        printf 'missing or empty enclave image input %s\n' "$artifact" >&2
        exit 1
    fi
    install -m 0400 "$input/$artifact" "$staged/$artifact"
done

image_name=ur-enclave.raw
for leg in first second; do
    run_dir="$work/$leg"
    mkdir -p "$run_dir/source" "$run_dir/home" "$run_dir/tmp"
    mkdir -m 0700 "$run_dir/runtime"
    tar -xf "$archive" -C "$run_dir/source"
    if ! (
        cd "$run_dir"
        env HOME="$run_dir/home" TMPDIR="$run_dir/tmp" \
            XDG_CACHE_HOME="$run_dir/home/.cache" XDG_CONFIG_HOME="$run_dir/home/.config" \
            XDG_DATA_HOME="$run_dir/home/.local/share" XDG_STATE_HOME="$run_dir/home/.local/state" \
            XDG_RUNTIME_DIR="$run_dir/runtime" \
            "$run_dir/source/enclave/image/build.sh" "$staged" "$run_dir/image" "$version"
    ); then
        printf '%s enclave image build failed\n' "$leg" >&2
        exit 1
    fi
    image="$run_dir/image/$image_name"
    if ! test -f "$image" || ! test -s "$image" || test -L "$image"; then
        printf '%s enclave image build produced no regular image\n' "$leg" >&2
        exit 1
    fi
done

first="$work/first/image/$image_name"
second="$work/second/image/$image_name"
if ! cmp -s "$first" "$second"; then
    echo 'the two verified enclave images differ or cannot be compared' >&2
    exit 1
fi

mkdir -p "$output"
pending=$(mktemp "$output/.$image_name.XXXXXXXX")
install -m 0644 "$first" "$pending"
python3 -c 'import os, sys; os.replace(sys.argv[1], sys.argv[2])' "$pending" "$output/$image_name"
pending=
