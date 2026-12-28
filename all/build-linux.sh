#!/usr/bin/env bash
# Build the URnetwork Linux artifacts from the LOCAL working tree: the cgo SDK
# zip (sdk/cgo cross-build via zig, native on this macOS host) and, per arch
# (amd64 + arm64, Ubuntu 22.04 and 24.04 containers via linux/build.sh):
#   urnetwork-daemon_<version>_<arch>.deb
#   urnetwork-daemon-<version>-<arch>.install.tar.gz
#   urnetwork-daemon-<version>.<rpmarch>.rpm (rpmarch = x86_64|aarch64)
#   urnetwork-daemon-<version>-<pkgarch>.pkg.tar.zst (pkgarch = x86_64|aarch64)
#   URnetwork-<version>-<arch>.AppImage (no .zsync)
#
# This is the linux build part of run.sh, extracted so it can also run
# standalone. It uses the local branches AS-IS — no pulls, no checkouts, no
# version staging — and assumes run.sh (or the operator) already configured
# every repo on the correct version branch. Standalone, run it to (re)build the
# linux artifacts without a release, e.g. after a flaky container build.
#
# Inputs (env, all optional):
#   BUILD_HOME             build home (default: this script's parent dir)
#   EXTERNAL_WARP_VERSION  release version, e.g. 2026.7.6-985989570 (default:
#                          from the v<version> branch of $BUILD_HOME/linux)
#   WARP_VERSION           internal version, e.g. 2026.7.6+985989570 (default:
#                          EXTERNAL_WARP_VERSION with the last '-' as a '+')
#   OUT_DIR                where the deb/tarball/rpm/Arch/AppImage artifacts land;
#                          existing ones in it are removed so the caller never
#                          picks up stale ones
#                          (default: ${BUILD_OUT:-$BUILD_HOME/out}/desktop/linux)
#   ARCHES                 forwarded to linux/build.sh (default "amd64 arm64")
#   ROLES                  forwarded to linux/build.sh: which halves to build,
#                          subset of "daemon gui" (default both). See that
#                          script's header.
#   UR_SKIP_TESTS         1 omits unit tests; ordinary release default remains enabled.
#   UR_REQUIRE_RPM         forwarded: make a missing/failed .rpm fatal
#                          (default false — warn and carry on)
#   UR_REQUIRE_ARCH_PKG    forwarded: the same for the Arch .pkg.tar.zst
#   UR_UNLOCK_DIR          a built ur-unlock with its four files, for the daemon
#                          packages, at <dir>/linux/<arch>/. Default: built here
#                          from $BUILD_HOME/sidecar/cli/ur-unlock. With
#                          UR_SKIP_SDK_BUILD=1, which promises no Go, nothing is
#                          built and the packages carry none.
#   UR_REQUIRE_UNLOCK      1 or true: a daemon package without ur-unlock is an
#                          error (default false — warn and carry on;
#                          run.sh sets it)
#   UR_HELPER_DIR          what the AppImage has beside the app, ur-engine and
#                          go-apps/, at <dir>/linux/<arch>/, as app-helpers.sh
#                          makes them. Default: made here, or none, as above
#   UR_REQUIRE_HELPERS     1 or true: an AppImage without them is an error
#                          (default false; run.sh sets it)
#   UR_SKIP_SDK_BUILD      1 = the cgo SDK output is ALREADY in
#                          sdk/cgo/build/ (linux/<arch>/libURnetworkSdk.so +
#                          URnetworkSdkLinux.zip); do not rebuild it. Default
#                          0 — the release host always builds it here.
#
#                          It packages an SDK built elsewhere without Go, the
#                          zig cross toolchain or the 253 MB sdk submodule.
#                          The output assertions below still run either way,
#                          and THEY are what gates the packaging step — a
#                          skipped build with nothing staged fails exactly as a
#                          failed build does.
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export BUILD_HOME="${BUILD_HOME:-$(dirname "$here")}"

# Optionally stage local working-tree repos over the build root so this builds
# LOCAL (possibly uncommitted) changes. No-op unless SRC_HOME / SRC_<REPO> is set
# (release builds via run.sh stage BUILD_HOME themselves and pass no SRC_*).
# shellcheck source=stage-local-repos.sh
# sdk/cgo/go.mod replaces sdk, connect, gvisor, glog, quic-go, goidenticons, operator-core, sidecar,
# proxy and userwireguard with local paths. Stage the complete dependency closure together.
source "$here/stage-local-repos.sh"
stage_local_repos sdk connect gvisor glog quic-go goidenticons operator-core sidecar proxy userwireguard linux

# The local branches are the source of truth: when the caller doesn't pass the
# version (run.sh exports it), read it off the linux repo's v<version> branch.
if [ -z "${EXTERNAL_WARP_VERSION:-}" ]; then
  branch="$(git -C "$BUILD_HOME/linux" branch --show-current)"
  case "$branch" in
    v?*) EXTERNAL_WARP_VERSION="${branch#v}" ;;
    *)
      echo "ERROR: set EXTERNAL_WARP_VERSION or put $BUILD_HOME/linux on its v<version> branch (currently: ${branch:-detached})" >&2
      exit 1
      ;;
  esac
fi
if [ -z "${WARP_VERSION:-}" ]; then
  case "$EXTERNAL_WARP_VERSION" in
    # <base>-<version_code> -> <base>+<version_code>
    *-*) WARP_VERSION="${EXTERNAL_WARP_VERSION%-*}+${EXTERNAL_WARP_VERSION##*-}" ;;
    *) WARP_VERSION="$EXTERNAL_WARP_VERSION" ;;
  esac
fi
export EXTERNAL_WARP_VERSION WARP_VERSION

# Preflight the packaging scripts HERE, before the (expensive) container image
# build, and diagnose the overwhelmingly common cause: this pipeline builds
# $BUILD_HOME/linux, a release-staged checkout, NOT your working tree. Anything
# uncommitted — which packaging/ is, while the AppImage migration lands — is
# absent there unless stage_local_repos copied it in, and that is a no-op until
# SRC_HOME/SRC_LINUX is set. Without this check the failure surfaces deep inside
# the container as "the linux repo is missing packaging scripts", which reads as
# "they were never written" rather than "they were never staged".
for _p in packaging/make-deb.sh packaging/make-install-tarball.sh packaging/make-appimage.sh; do
  [ -f "$BUILD_HOME/linux/$_p" ] && continue
  {
    echo "ERROR: $BUILD_HOME/linux/$_p is missing."
    if [ -f "${SRC_HOME:-/nonexistent}/linux/$_p" ] || [ -f "${SRC_LINUX:-/nonexistent}/$_p" ]; then
      echo "       It EXISTS in the local source you pointed at, so staging did not copy it."
      echo "       Check the rsync excludes in all/stage-local-repos.sh."
    else
      echo "       This pipeline builds \$BUILD_HOME/linux (a release-staged checkout),"
      echo "       not your working tree. Uncommitted files are only present there if"
      echo "       stage_local_repos copied them in, which needs SRC_HOME or SRC_LINUX:"
      echo ""
      echo "         SRC_HOME=\$HOME/urnetwork EXTERNAL_WARP_VERSION=0.0.0-0 $0"
      echo ""
      echo "       (EXTERNAL_WARP_VERSION is required when staging local sources: the"
      echo "       auto-detect reads a v<version> branch, which a working tree is not on.)"
      echo "       Otherwise commit + push the linux repo so the release checkout has it."
    fi
  } >&2
  exit 1
done

# make-rpm.sh is preflighted here too, but softly, unlike the three above. It
# is newer than they are, so a checkout that predates it must still produce
# the artifacts it does have in a standalone build. make-arch.sh below gets the
# same treatment under UR_REQUIRE_ARCH_PKG. A release sets both. When run.sh's
# uploads sat in one `if build-linux.sh`, a hard exit here would have cost
# the release its .deb, its tarball, its AppImage AND the SDK zip over one
# missing file. UR_REQUIRE_RPM=true restores the gate, which is what run.sh
# sets.
if [ ! -f "$BUILD_HOME/linux/packaging/make-rpm.sh" ]; then
  if [ "${UR_REQUIRE_RPM:-false}" = true ]; then
    {
      echo "ERROR: $BUILD_HOME/linux/packaging/make-rpm.sh is missing and UR_REQUIRE_RPM=true."
      echo "       Same cause as the block above: this pipeline builds \$BUILD_HOME/linux,"
      echo "       a release-staged checkout, NOT your working tree — see SRC_HOME/SRC_LINUX."
    } >&2
    exit 1
  fi
  {
    echo "WARNING: $BUILD_HOME/linux/packaging/make-rpm.sh is missing — this build will"
    echo "         produce no .rpm. (Same staging caveat as above: \$BUILD_HOME/linux is a"
    echo "         release-staged checkout, not your working tree.)"
    echo "         Set UR_REQUIRE_RPM=true to make this fatal instead."
  } >&2
fi

if [ ! -f "$BUILD_HOME/linux/packaging/make-arch.sh" ]; then
  if [ "${UR_REQUIRE_ARCH_PKG:-false}" = true ]; then
    {
      echo "ERROR: $BUILD_HOME/linux/packaging/make-arch.sh is missing and UR_REQUIRE_ARCH_PKG=true."
      echo "       Same cause as the block above: this pipeline builds \$BUILD_HOME/linux,"
      echo "       a release-staged checkout, NOT your working tree — see SRC_HOME/SRC_LINUX."
    } >&2
    exit 1
  fi
  {
    echo "WARNING: $BUILD_HOME/linux/packaging/make-arch.sh is missing — this build will"
    echo "         produce no .pkg.tar.zst. (Same staging caveat as above: \$BUILD_HOME/linux is a"
    echo "         release-staged checkout, not your working tree.)"
    echo "         Set UR_REQUIRE_ARCH_PKG=true to make this fatal instead."
  } >&2
fi

OUT_DIR="${OUT_DIR:-${BUILD_OUT:-$BUILD_HOME/out}/desktop/linux}"
mkdir -p "$OUT_DIR"
# Clear stale artifacts of every type this build produces (run.sh globs OUT_DIR
# to upload, so anything left here would sail into the release).
#
# Includes the .sha256/.asc SIDECARS: they carry the version in their name, so
# a version change orphans the previous set rather than overwriting it, and an
# orphaned checksum that no longer matches any artifact is worse than none.
# Also sweeps *.snap — nothing produces those since the AppImage migration, but
# a pre-migration tree still has them sitting next to the real artifacts.
rm -f "$OUT_DIR"/*.deb "$OUT_DIR"/*.install.tar.gz "$OUT_DIR"/*.rpm \
    "$OUT_DIR"/*.pkg.tar.zst \
      "$OUT_DIR"/*.AppImage "$OUT_DIR"/*.AppImage.zsync \
      "$OUT_DIR"/*.sha256 "$OUT_DIR"/*.asc \
      "$OUT_DIR"/*.snap

# SDK desktop library — cross-builds natively on this macOS host (zig cc,
# pinning the glibc floor). One-time toolchain install: (cd sdk/cgo && make init)
#
# This script BUILDS; it must never modify the sources it is handed. Module
# preparation (`go mod tidy` for the sibling-replace graph, which regenerates
# the git-ignored sdk/cgo/go.sum) belongs to run.sh's version staging, upstream
# of here — so a build can never silently move a dependency version, and the
# artifact always corresponds to the tree as given. Check and fail with the
# command to run; do not run it.
#
# UR_SKIP_SDK_BUILD=1 short-circuits the gate TOGETHER WITH the build, and that
# pairing is deliberate: with nothing to compile there is no module graph to
# prepare, and demanding go.sum anyway would force a packaging-only run to check
# out the 253 MB sdk submodule for a file it never opens.
if [ "${UR_SKIP_SDK_BUILD:-0}" = 1 ]; then
  echo ">>> UR_SKIP_SDK_BUILD=1 — using the sdk/cgo/build output already staged"
  echo "    (the per-arch .so and zip assertions below still run)"
elif [ ! -f "$BUILD_HOME/sdk/cgo/go.sum" ]; then
  {
    echo "ERROR: $BUILD_HOME/sdk/cgo/go.sum is missing."
    echo "       It is git-ignored and generated, normally by run.sh's version"
    echo "       staging. This script does not modify sources, so prepare the"
    echo "       module graph first:"
    echo ""
    echo "         (cd $BUILD_HOME/sdk/cgo && go mod tidy)"
    echo ""
    echo "       Review the go.mod diff before you keep it — a tidy here also"
    echo "       upgrades indirect deps (quic-go, gvisor, x/crypto, …)."
  } >&2
  exit 1
else
  echo ">>> building the linux cgo sdk ($WARP_VERSION)"
  # The staging directory deliberately preserves generated output, so remove
  # every artifact this invocation owns before calling make. This is a second
  # fail-closed boundary behind sdk/cgo/Makefile's command chaining: even if a
  # future recipe accidentally masks a failed cross-compile, an older .so or
  # zip cannot satisfy the assertions below and enter a new release.
  rm -f \
    "$BUILD_HOME/sdk/cgo/build/linux/amd64/libURnetworkSdk.so" \
    "$BUILD_HOME/sdk/cgo/build/linux/arm64/libURnetworkSdk.so" \
    "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"
  (cd "$BUILD_HOME/sdk/cgo" && WARP_VERSION="$WARP_VERSION" make build_linux)
fi

# The cgo Makefile propagates each cross-compile failure, and the pre-build
# removal above prevents stale output from surviving one. Keep independent
# artifact assertions here because this script is the packaging trust boundary:
# a partial or externally supplied SDK must never reach linux/build.sh.
for a in amd64 arm64; do
  so="$BUILD_HOME/sdk/cgo/build/linux/$a/libURnetworkSdk.so"
  if [ ! -f "$so" ]; then
    echo "ERROR: $so not built." >&2
    if [ "${UR_SKIP_SDK_BUILD:-0}" = 1 ]; then
      echo "       UR_SKIP_SDK_BUILD=1, so nothing here built it: whatever staged" >&2
      echo "       sdk/cgo/build did not produce this arch. Check the job that did." >&2
    else
      echo "       Is the linux cross toolchain installed? (cd sdk/cgo && make init)" >&2
    fi
    exit 1
  fi
done

# The zip, not the loose .so files, is what build.sh hands to fetch-deps.sh.
# Assert it independently of make for the same trust-boundary reason.
SDK_ZIP="$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"
if [ ! -s "$SDK_ZIP" ]; then
  echo "ERROR: $SDK_ZIP is missing or empty — the sdk zip step did not run" >&2
  exit 1
fi

# ur-unlock, the helper behind the system's unlock prompt, which the daemon packages put beside urnetworkd
# (linux/packaging/lib/common.sh stage_ur_unlock), with the four files beside its source that they install. The app runs the
# sidecar in its own process, so no package carries ur (sidecar/DESIGN.md 18.4; linux/verify.sh refuses one that does).
# CGO_ENABLED=0, so the glibc floor does not concern it. Into a scratch directory: this script never writes a source tree.
package_work="$(mktemp -d)"
trap 'rm -rf "$package_work"' EXIT
case "${UR_REQUIRE_UNLOCK:-false}" in 1|true) UR_REQUIRE_UNLOCK=true ;; *) UR_REQUIRE_UNLOCK=false ;; esac
export UR_REQUIRE_UNLOCK
case " ${ROLES:-daemon gui} " in
  *" daemon "*)
    if [ -z "${UR_UNLOCK_DIR:-}" ] && [ "${UR_SKIP_SDK_BUILD:-0}" != 1 ]; then
      unlock_work="$package_work/unlock"
      unlock="$BUILD_HOME/sidecar/cli/ur-unlock"
      for a in ${ARCHES:-amd64 arm64}; do
        echo ">>> building ur-unlock for linux/$a"
        mkdir -p "$unlock_work/linux/$a"
        env GOFLAGS=-mod=readonly GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH="$a" \
          go -C "$BUILD_HOME/sidecar/cli" build -trimpath -ldflags "-s -w" -o "$unlock_work/linux/$a/ur-unlock" ./ur-unlock
        cp "$unlock/network.ur.unlock.policy" "$unlock/network.ur.Unlock1.conf" "$unlock/network.ur.Unlock1.service" \
          "$unlock/ur-unlock.service" "$unlock_work/linux/$a/"
      done
      UR_UNLOCK_DIR="$unlock_work"
    fi
    if [ -z "${UR_UNLOCK_DIR:-}" ] && [ "$UR_REQUIRE_UNLOCK" = true ]; then
      echo "ERROR: UR_REQUIRE_UNLOCK=true and no UR_UNLOCK_DIR: the daemon packages would have no ur-unlock" >&2
      exit 1
    fi
    ;;
esac
export UR_UNLOCK_DIR="${UR_UNLOCK_DIR:-}"

# What the app has beside itself in the AppImage (app-helpers.sh). The daemon packages hold no window program, so they get
# none of it.
case "${UR_REQUIRE_HELPERS:-false}" in 1|true) UR_REQUIRE_HELPERS=true ;; *) UR_REQUIRE_HELPERS=false ;; esac
export UR_REQUIRE_HELPERS
case " ${ROLES:-daemon gui} " in
  *" gui "*)
    if [ -z "${UR_HELPER_DIR:-}" ] && [ "${UR_SKIP_SDK_BUILD:-0}" != 1 ]; then
      helper_targets=()
      for a in ${ARCHES:-amd64 arm64}; do helper_targets+=("linux/$a"); done
      "$here/app-helpers.sh" "$package_work/helpers" "${helper_targets[@]}"
      UR_HELPER_DIR="$package_work/helpers"
    fi
    if [ -z "${UR_HELPER_DIR:-}" ] && [ "$UR_REQUIRE_HELPERS" = true ]; then
      echo "ERROR: UR_REQUIRE_HELPERS=true and no UR_HELPER_DIR: the AppImage would have no ur-engine and no go-apps" >&2
      exit 1
    fi
    ;;
esac
export UR_HELPER_DIR="${UR_HELPER_DIR:-}"

# Deb + install tarball + rpm + Arch package + AppImage — built per arch in the
# Ubuntu containers (meson build + the linux repo's packaging scripts); arm64
# native, amd64 under qemu emulation. The .deb, the tarball, the .rpm and the
# Arch package all come out of the same staging tree in the same ROLE=daemon
# container, so they cannot ship different daemons. See linux/README.md.
echo ">>> building the linux deb/tarball/rpm/AppImage artifacts ($EXTERNAL_WARP_VERSION)"
LINUX_DIR="$BUILD_HOME/linux" \
SDK_ZIP="$SDK_ZIP" \
OUT_DIR="$OUT_DIR" \
VERSION="$EXTERNAL_WARP_VERSION" \
    "$here/linux/build.sh"
