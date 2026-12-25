#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
# In the builder, without network: Debian's kernel with the recipe's kernel.config, as OUT/linux-image-ur-enclave.deb.
# usage: kernel.sh SOURCE RECIPE OUT
# SOURCE holds Debian's linux-source-<series> and linux-config-<series> packages of the version to build, as
# `apt-get download` checked them: take the newest of trixie-security.
set -euo pipefail
source=$1 recipe=$2 out=$3
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for package in "$source"/linux-source-*.deb "$source"/linux-config-*.deb; do dpkg-deb -x "$package" "$work/debian"; done
tar --extract --directory "$work" --file "$work"/debian/usr/src/linux-source-*.tar.xz
cd "$work"/linux-source-*/
xz --decompress --stdout "$(find "$work/debian" -name config.amd64_none_cloud-amd64.xz)" > .config
cat "$recipe/kernel.config" >> .config
# ublk selects io_uring, which the recipe leaves out
scripts/config --disable BLK_DEV_UBLK --disable IO_URING --set-str LOCALVERSION -ur-enclave --disable LOCALVERSION_AUTO \
    --enable DEBUG_INFO_NONE --disable DEBUG_INFO_BTF --set-str SYSTEM_TRUSTED_KEYS ''
make -s olddefconfig
while IFS= read -r setting; do
    grep -Fxq -- "$setting" .config || { echo "the kernel can't have $setting" >&2; exit 1; }
done < "$recipe/kernel.config"
make -s -j"$(nproc)" bindeb-pkg KDEB_PKGVERSION="$(make -s kernelversion)" DPKG_FLAGS=-d > "$work/log" 2>&1 || { tail -n 30 "$work/log" >&2; exit 1; }
rm -f "$work"/linux-image-*-dbg_*.deb
dpkg-deb -R "$work"/linux-image-*-ur-enclave_*.deb "$work/package"
# the name that the recipe's package list has
sed -i 's/^Package: .*/Package: linux-image-ur-enclave/' "$work/package/DEBIAN/control"
dpkg-deb --root-owner-group --build "$work/package" "$out/linux-image-ur-enclave.deb" > /dev/null
