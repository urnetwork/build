#!/usr/bin/env bash
# The Linux packages of ur's release (DESIGN.md §4.10; REPO-M1-03; plan-REPO-small-readings #9): per
# architecture, ur_<version>_<arch>.deb, ur-<version>.<rpmarch>.rpm and
# ur-<version>-<pkgarch>.pkg.tar.zst from the one template ur/nfpm.yaml, by nfpm v2.47.0 in
# build/all/linux's daemon image, which pins and checksums it and which build-linux.sh builds earlier in
# the same release. Each holds /usr/bin/ur and the git helper links, with ur, ur-engine, the local engine's helper, and the
# engine's library in /usr/lib/ur/<version>/ (DESIGN-COMPUTE §6.5, CO-274), and LICENSE and NOTICE under /usr/share/doc/ur; and
# ur tun's root helper in /usr/libexec/urnetwork with its two unit templates, switched off (DESIGN.md
# §17.11.1); no dependency, maintainer script or unit of the daemon's (Q-CORE-3). Then
# ur/distro-smoke.sh installs each on its distributions with no network, and removes it.
#
# Traps from linux/packaging: VERSION splits at its last hyphen into nfpm's version and release, or nfpm
# emits 2026.7.6~985989570, which sorts below the base; nfpm expands no environment variable in
# contents[].src, so this renders the template itself; rpm and pacman spell the arch x86_64 and aarch64
# while the deb keeps amd64 and arm64. Containers run with --network none, so a fetch cannot hide a
# dependency.
#
# Inputs (env), set by build-ur.sh: UR_BIN_DIR, OUT_DIR, BUILD_HOME, EXTERNAL_WARP_VERSION,
# VERSION_BASE, VERSION_RELEASE, GO_MOD_VERSION, SOURCE_DATE_EPOCH.
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=ur/lib.sh
source "$here/ur/lib.sh"
for variable in UR_BIN_DIR OUT_DIR BUILD_HOME EXTERNAL_WARP_VERSION VERSION_BASE VERSION_RELEASE GO_MOD_VERSION SOURCE_DATE_EPOCH; do
  [ -n "${!variable:-}" ] || ur_die "set $variable (build-ur.sh does)"
done
sidecar_module="$(ur_sidecar_module)"

case "$(uname -m)" in
  arm64 | aarch64) image_arch=arm64 ;;
  x86_64) image_arch=amd64 ;;
  *) ur_die "no daemon image for $(uname -m)" ;;
esac
image="urnetwork-linux-builder-daemon:$image_arch"
docker image inspect "$image" > /dev/null 2>&1 ||
  ur_die "$image is not built here; build-linux.sh builds it from build/all/linux/Dockerfile.daemon, which pins nfpm"

# Renders ur/nfpm.yaml for one architecture, with the paths the container sees. The names after it are those of the
# engine's library, which stand where the template says @ENGINE_FILES@.
ur_nfpm_render() {
  local arch="$1" name entries="$work/$1-engine-files.yaml"
  shift
  for name in "$@"; do
    printf '  - src: "/stage/%s"\n    dst: /usr/lib/ur/%s/%s\n    file_info:\n      mode: 0644\n      owner: root\n      group: root\n' \
      "$name" "$VERSION_BASE-$VERSION_RELEASE" "$name"
  done > "$entries"
  sed -e "/^@ENGINE_FILES@$/r $entries" -e "/^@ENGINE_FILES@$/d" \
    -e "s|@ARCH@|$arch|g" \
    -e "s|@VERSION_BASE@|$VERSION_BASE|g" \
    -e "s|@VERSION_RELEASE@|$VERSION_RELEASE|g" \
    -e "s|@BINARY@|/stage/ur|g" \
    -e "s|@ENGINE@|/stage/ur-engine|g" \
    -e "s|@TUN_HELPER@|/stage/ur-tun-helper|g" \
    -e "s|@TUN_HELPER_UNITS@|/stage|g" \
    -e "s|@LICENSE@|/stage/LICENSE|g" \
    -e "s|@NOTICE@|/stage/NOTICE|g" \
    "$here/ur/nfpm.yaml"
}

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
for arch in amd64 arm64; do
  case "$arch" in
    amd64) package_arch=x86_64 ;;
    arm64) package_arch=aarch64 ;;
  esac
  stage="$work/$arch"
  mkdir -p "$stage"
  [ -s "$UR_BIN_DIR/linux/$arch/ur" ] || ur_die "no linux/$arch ur at $UR_BIN_DIR/linux/$arch/ur"
  [ -s "$UR_BIN_DIR/linux/$arch/ur-engine" ] || ur_die "no linux/$arch ur-engine at $UR_BIN_DIR/linux/$arch/ur-engine"
  cp "$UR_BIN_DIR/linux/$arch/ur" "$stage/ur"
  cp "$UR_BIN_DIR/linux/$arch/ur-engine" "$stage/ur-engine"
  [ -s "$UR_BIN_DIR/linux/$arch/ur-tun-helper" ] || ur_die "no linux/$arch ur-tun-helper at $UR_BIN_DIR/linux/$arch/ur-tun-helper"
  cp "$UR_BIN_DIR/linux/$arch/ur-tun-helper" "$stage/ur-tun-helper"
  cp "$sidecar_module/cli/ur-tun-helper/units/ur-tun-helper@.socket" "$sidecar_module/cli/ur-tun-helper/units/ur-tun-helper@.service" "$stage/"
  chmod 0755 "$stage/ur" "$stage/ur-engine" "$stage/ur-tun-helper"
  engine_files="$(ur_engine_files "$UR_BIN_DIR/linux/$arch")" || exit 1
  for name in $engine_files; do
    cp "$UR_BIN_DIR/linux/$arch/$name" "$stage/$name"
    chmod 0644 "$stage/$name"
  done
  cp "$sidecar_module/LICENSE" "$sidecar_module/NOTICE" "$stage/"
  # shellcheck disable=SC2086 # names without a space, one a line
  ur_nfpm_render "$arch" $engine_files > "$stage/nfpm.yaml"
  for packager in deb rpm archlinux; do
    case "$packager" in
      deb) name="ur_${EXTERNAL_WARP_VERSION}_${arch}.deb" ;;
      rpm) name="ur-${EXTERNAL_WARP_VERSION}.${package_arch}.rpm" ;;
      archlinux) name="ur-${EXTERNAL_WARP_VERSION}-${package_arch}.pkg.tar.zst" ;;
    esac
    echo ">>> $name"
    rm -f "$OUT_DIR/$name"
    docker run --rm --network none --platform "linux/$image_arch" \
      -e SOURCE_DATE_EPOCH="$SOURCE_DATE_EPOCH" \
      -v "$stage:/stage:ro" -v "$OUT_DIR:/out" \
      "$image" nfpm package --config /stage/nfpm.yaml --packager "$packager" --target "/out/$name"
    [ -s "$OUT_DIR/$name" ] || ur_die "nfpm wrote no $name"
  done
done

"$here/ur/distro-smoke.sh" "$OUT_DIR" "$EXTERNAL_WARP_VERSION"
