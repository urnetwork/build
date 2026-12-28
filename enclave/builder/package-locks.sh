#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
# In the builder, with network: write guest.packages.lock and container.packages.lock into OUT from the recipe's package
# lists and its pinned snapshot, whose signatures apt checks. The recipe refuses an image that differs from them.
# usage: package-locks.sh RECIPE OUT KERNEL_DEB [debian|ubuntu]
set -eu
export LC_ALL=C
recipe=$1 out=$2 kernel=$3 distribution=${4:-debian}
case "$distribution" in
    debian) snapshot="$recipe/snapshot.conf" suite=trixie components=main keyring=/usr/share/keyrings/debian-archive-keyring.gpg ;;
    ubuntu) snapshot="$recipe/ubuntu/snapshot.conf" suite=noble components='main universe' keyring=/usr/share/keyrings/ubuntu-archive-keyring.gpg ;;
    *) echo 'the distribution is debian or ubuntu' >&2; exit 2 ;;
esac
mirror=$(sed -n 's/^Mirror=//p' "$snapshot")
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT HUP INT TERM
mkdir -p "$root/etc/apt/preferences.d" "$root/state/lists/partial" "$root/cache/archives/partial" "$root/local"
: > "$root/status"
# the kernel is the release's own package, so apt needs an index of it
cp "$kernel" "$root/local/linux-image-ur-enclave.deb"
(cd "$root/local" && dpkg-scanpackages . /dev/null > Packages 2> /dev/null)
{
    echo "deb [signed-by=$keyring check-valid-until=no] $mirror $suite $components"
    echo "deb [trusted=yes] file:$root/local ./"
} > "$root/etc/apt/sources.list"
apt() {
    apt-get -o Dir::Etc="$root/etc/apt" -o Dir::State="$root/state" -o Dir::State::status="$root/status" -o Dir::Cache="$root/cache" \
        -o APT::Architecture=amd64 -o APT::Architectures::=amd64 -o APT::Install-Recommends=false -o APT::Sandbox::User=root \
        -o Acquire::Retries=5 -o Debug::NoLocking=1 "$@"
}
apt -qq update
apt-cache -o Dir::Etc="$root/etc/apt" -o Dir::State="$root/state" -o Dir::State::status="$root/status" -o Dir::Cache="$root/cache" dumpavail |
    awk '$1 == "Package:" { name = $2 } $0 == "Multi-Arch: same" { print name, "same" }' | sort -u > "$root/same"
for role in container guest; do
    # what mkosi installs first, and then the recipe's list
    apt -qq --simulate install '?essential' base-files $(cat "$recipe/$role/packages"; cat "$recipe/$role/packages.$distribution" 2>/dev/null) > "$root/$role"
    # dpkg-query names a package that may stand beside another architecture's with its own
    sed -n 's/^Inst \([^ ]*\) (\([^ ]*\) .*/\1 \2/p' "$root/$role" | sed 's/:amd64 / /' | sort -u |
        join -a 1 - "$root/same" | awk '{ print $1 (NF == 3 ? ":amd64" : "") "=" $2 }' | sort -u > "$out/$role.packages.lock"
    test -s "$out/$role.packages.lock"
done
