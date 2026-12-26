#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
# Prepare the input directory of build.sh from one Sidecar commit (ENC-M14-17): ur with the tag ur_enclave, the container's
# Rust toolchain, jj's archive, the check tools of program templates, the kernel package and the package locks, listed in
# artifacts.sha256. Everything fetched is held to a pin of the recipe. What was fetched and has to run, runs in the
# builder without network. Nothing is uploaded.
#
#   docker build -t ur-enclave-builder:local enclave/builder
#   enclave/inputs.sh ABSOLUTE_SIDECAR_REPOSITORY ABSOLUTE_KERNEL ABSOLUTE_CACHE ABSOLUTE_OUTPUT_DIRECTORY [debian|ubuntu]
#
# The Sidecar repository is checked out at the commit, with the repositories its go.mod names beside it. KERNEL is the
# folder with Debian's linux-source and linux-config packages (builder/kernel.sh), or a linux-image-ur-enclave.deb made
# before. CACHE keeps what was fetched between runs. OUTPUT is a new directory.
# The Go on PATH has the version that sidecar's go.mod names: ur's Makefile takes no other.
set -euo pipefail

if [ "$#" -ne 4 ] && [ "$#" -ne 5 ]; then
    sed -n '9,10s/^#   //p' "$0" >&2
    exit 2
fi
sidecar=$1 kernel=$2 cache=$3 output=$4 distribution=${5:-debian}
for path in "$sidecar" "$kernel" "$cache" "$output"; do
    case "$path" in /*) ;; *) echo 'use absolute paths' >&2; exit 2 ;; esac
done
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
# a release commit has the root module, and the recipe with it, in its version folder (all/run.sh's go_mod_fork)
recipes=()
for recipe in "$sidecar/enclave/image" "$sidecar"/v[0-9]*/enclave/image; do
    if [ -d "$recipe" ]; then recipes+=("$recipe"); fi
done
[ "${#recipes[@]}" -eq 1 ] || { echo "$sidecar has the image recipe in ${#recipes[@]} folders, not in one" >&2; exit 1; }
recipe=${recipes[0]}
builder=${UR_ENCLAVE_BUILDER:-ur-enclave-builder:local}
mkdir -p "$cache"
mkdir "$output"

# in_builder <network> <docker run's own arguments> -- <command>: as this user, who owns what it writes
in_builder() {
    local network=$1 mounts=()
    shift
    while [ "$1" != -- ]; do mounts+=("$1"); shift; done
    shift
    docker run --rm --network "$network" --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$recipe:/recipe:ro" -v "$here/builder:/builder:ro" \
        "${mounts[@]}" --entrypoint "$1" "$builder" "${@:2}"
}

# fetched <sha256> <url>: the file's path in the cache
fetched() {
    if ! printf '%s  %s\n' "$1" "$cache/$1" | sha256sum --check --status 2> /dev/null; then
        curl --fail --silent --show-error --location --retry 3 --output "$cache/$1.part" "$2"
        printf '%s  %s\n' "$1" "$cache/$1.part" | sha256sum --check --quiet >&2
        mv -f "$cache/$1.part" "$cache/$1"
    fi
    printf '%s\n' "$cache/$1"
}
pin() { sed -n "s/^$1=//p" "$recipe/jj.lock"; }

echo 'ur' >&2
make -C "$sidecar/cli" enclave OUT="$output/build" >&2
mv "$output/build/linux/amd64/ur-enclave" "$output/ur"
rm -r "$output/build"
# without the tag it enrolls and then ends as failed
go version -m "$output/ur" | grep -Eq '^\s*build\s+-tags=(.*,)?ur_enclave(,|$)' || { echo 'this ur has no tag ur_enclave' >&2; exit 1; }

echo 'jj' >&2
cp "$(fetched "$(pin sha256)" "$(pin url)")" "$output/jj.tar.gz"

echo 'the Rust toolchain' >&2
work=$(mktemp -d "$cache/work.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/rust"
while read -r sha256 _ url; do
    # an archive is <name>/<component>/{bin,lib,share}
    tar --extract --xz --file "$(fetched "$sha256" "$url")" --directory "$work/rust" --strip-components=2 --exclude='*/manifest.in' --exclude='*/share/doc/rust/html'
done < "$recipe/rust-toolchain.lock"
grep -Fq "\"$(sed -n 's/.* rustc-\([0-9.]*\)-.*/\1/p' "$recipe/rust-toolchain.lock")\"" "$recipe/rust-toolchain.toml" || { echo 'rust-toolchain.lock and rust-toolchain.toml name two versions' >&2; exit 1; }
tar --create --file "$output/rust-toolchain.tar" --directory "$work/rust" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@946684800 .

echo 'the check tools' >&2
python3 -B "$recipe/template-tools/template_tools.py" fetch "$cache/template-tools"
in_builder none -v "$cache/template-tools:/files:ro" -v "$work:/work" -e TMPDIR=/work -- python3 -I -B /recipe/template-tools/template_tools.py pack /files /work/tools
cmp "$work/tools/tools.sha256" "$recipe/template-tools/tools.sha256"
tar --create --file "$output/template-tools.tar" --directory "$work/tools" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@946684800 \
    --exclude=./tools.json --exclude=./tools.sha256 .

echo 'the kernel' >&2
if [ -d "$kernel" ]; then
    in_builder none -v "$kernel:/kernel:ro" -v "$output:/output" -- bash /builder/kernel.sh /kernel /recipe /output
else
    cp "$kernel" "$output/linux-image-ur-enclave.deb"
fi

echo 'the package locks' >&2
in_builder bridge -v "$output:/output" -- sh /builder/package-locks.sh /recipe /output /output/linux-image-ur-enclave.deb "$distribution"

chmod 0755 "$output/ur"
(cd "$output" && sha256sum ur rust-toolchain.tar jj.tar.gz template-tools.tar linux-image-ur-enclave.deb guest.packages.lock container.packages.lock > artifacts.sha256)
echo "the inputs are in $output" >&2
