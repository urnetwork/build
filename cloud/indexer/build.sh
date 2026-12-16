#!/bin/sh
# Builds a cloud indexer image twice from the same staged inputs and installs it only when both builds are
# byte for byte the same (DESIGN.md §19.11: two builders producing the same bytes; D-OPS-25, D-ENC-22).
#
#   build.sh ABSOLUTE_INPUT_DIRECTORY ABSOLUTE_OUTPUT_DIRECTORY IMAGE_VERSION gcp|aws
#
# The input directory holds ur.deb, the release's own ur_<version>_amd64.deb that SHA256SUMS lists,
# packages.lock, the complete sorted dpkg-query -W list of binary-package=version entries resolved from
# the pinned snapshot, ur's included, and artifacts.sha256 over both. It runs on a Linux builder with mkosi
# and writes ur-indexer-<cloud>.raw. The image differs between clouds only in the ur daemon and data disk
# instances it enables and in its time source.
set -eu

if test "$#" -ne 4; then
    echo 'usage: build.sh ABSOLUTE_INPUT_DIRECTORY ABSOLUTE_OUTPUT_DIRECTORY IMAGE_VERSION gcp|aws' >&2
    exit 2
fi
case "$1:$2" in
    /*:/*) ;;
    *) echo 'use absolute input and output directories' >&2; exit 2 ;;
esac
case "$3" in
    ''|*[!0-9A-Za-z._+-]*) echo 'invalid image version' >&2; exit 2 ;;
esac
case "$4" in
    gcp|aws) ;;
    *) echo 'the cloud is gcp or aws' >&2; exit 2 ;;
esac

input=$1
output=$2
version=$3
cloud=$4
recipe=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
export LC_ALL=C
# The pinned snapshot's timestamp, shared with mkosi.
SOURCE_DATE_EPOCH=$(sed -n 's/^Environment=SOURCE_DATE_EPOCH=//p' "$recipe/snapshot.conf")
case "$SOURCE_DATE_EPOCH" in
    ''|*[!0-9]*) echo 'missing snapshot build epoch' >&2; exit 1 ;;
esac
export SOURCE_DATE_EPOCH

work=$(mktemp -d)
publish=
cleanup() {
    rm -rf "$work"
    if test -n "$publish"; then
        rm -f "$publish"
    fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# Take private copies before checking hashes, and use those bytes for both builds.
staged="$work/inputs"
mkdir -m 0700 "$staged"
cp "$input/artifacts.sha256" "$staged/artifacts.sha256"
for artifact in ur.deb packages.lock; do
    cp "$input/$artifact" "$staged/$artifact"
    test -s "$staged/$artifact"
    if ! awk -v name="$artifact" 'length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/ && substr($0, 67) == name { count++ } END { exit count != 1 }' "$staged/artifacts.sha256"; then
        echo "missing digest for $artifact" >&2
        exit 1
    fi
done
test "$(wc -l < "$staged/artifacts.sha256")" -eq 2
chmod 0400 "$staged"/*
(cd "$staged" && sha256sum --check --strict artifacts.sha256)

sort -cu "$staged/packages.lock"
if grep -vqE '^[a-z0-9][a-z0-9+.-]*(:[a-z0-9-]+)?=[0-9][0-9A-Za-z+.:~_-]*$' "$staged/packages.lock"; then
    echo 'an unlocked package in the indexer' >&2
    exit 1
fi
if grep -Eq '^(openssh-server|dropbear|dropbear-bin|cloud-init|google-guest-agent|amazon-ssm-agent|qemu-guest-agent)(:[a-z0-9-]+)?=' "$staged/packages.lock"; then
    echo 'an access or provisioning service was locked into the indexer' >&2
    exit 1
fi
for package in $(cat "$recipe/packages") ur; do
    if ! grep -Eq "^${package}(:amd64)?=" "$staged/packages.lock"; then
        echo "no indexer version for $package" >&2
        exit 1
    fi
done

build() {
    profile="$work/$1"
    extra="$profile/mkosi.extra"
    mkdir -p "$profile/mkosi.pkgmngr/etc/apt/apt.conf.d" "$profile/mkosi.packages" "$extra"
    cp "$staged/packages.lock" "$profile/packages.lock"
    cp "$staged/ur.deb" "$profile/mkosi.packages/ur.deb"
    cp "$recipe/mkosi.finalize" "$profile/mkosi.finalize"
    # Snapshot Release files can be old. APT still verifies their signatures and package hashes.
    echo 'Acquire::Check-Valid-Until "false";' > "$profile/mkosi.pkgmngr/etc/apt/apt.conf.d/99snapshot"
    cat "$recipe/mkosi.conf" "$recipe/snapshot.conf" > "$profile/mkosi.conf"
    {
        echo '[Output]'
        printf 'ImageVersion=%s\n' "$version"
        echo '[Build]'
        printf 'Environment=UR_CLOUD=%s\n' "$cloud"
        echo '[Content]'
        printf 'Packages=%s\n' "$(paste -sd ' ' "$profile/packages.lock")"
    } >> "$profile/mkosi.conf"
    for unit in ur-daemon@.service ur-data-format@.service var-lib-ur.mount; do
        install -D -m 0644 "$recipe/$unit" "$extra/etc/systemd/system/$unit"
    done
    install -D -m 0755 "$recipe/ur-data-format" "$extra/usr/lib/ur/ur-data-format"
    install -D -m 0644 "$recipe/ur.sysusers" "$extra/usr/lib/sysusers.d/ur.conf"
    install -D -m 0644 "$recipe/80-ur-uplink.network" "$extra/etc/systemd/network/80-ur-uplink.network"
    install -D -m 0644 "$recipe/timesyncd-$cloud.conf" "$extra/etc/systemd/timesyncd.conf.d/ur-cloud.conf"
    install -D -m 0644 "$recipe/debian.sources" "$extra/etc/apt/sources.list.d/debian.sources"
    # The image's marker, by which ur update names the cloud wizard's planned move as this ur's way to
    # update (DESIGN-SECOND-PASS.md entry 17, CO-105).
    mkdir -p "$extra/etc/ur"
    printf 'ur-indexer %s %s\n' "$version" "$cloud" > "$extra/etc/ur/image"
    chmod 0644 "$extra/etc/ur/image"
    (cd "$profile" && mkosi build)
    test -f "$profile/ur-indexer.raw" && test ! -L "$profile/ur-indexer.raw"
}

build first
build second
if ! cmp -s "$work/first/ur-indexer.raw" "$work/second/ur-indexer.raw"; then
    echo 'the two indexer builds differ' >&2
    exit 1
fi

mkdir -p "$output"
publish=$(mktemp "$output/.ur-indexer-$cloud.raw.XXXXXX")
install -m 0644 "$work/first/ur-indexer.raw" "$publish"
mv -fT -- "$publish" "$output/ur-indexer-$cloud.raw"
publish=
