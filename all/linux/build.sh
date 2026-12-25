#!/usr/bin/env bash
# Build the URnetwork Linux release artifacts for amd64 + arm64 in Docker (plain
# Ubuntu 24.04 build image). Runs on the macOS build host; arm64 builds native,
# amd64 builds under qemu emulation. Called by build/all/build-linux.sh
# (run.sh's linux build part).
#
# Per arch this produces, in OUT_DIR (names are NORMATIVE — linux/MIGRATION.md
# "Artifact filenames"; run.sh globs for exactly these):
#   urnetwork-daemon_<version>_<arch>.deb
#   urnetwork-daemon-<version>-<arch>.install.tar.gz
#   urnetwork-daemon-<version>.<rpmarch>.rpm  (rpmarch = x86_64|aarch64)
#   urnetwork-daemon-<version>-<pkgarch>.pkg.tar.zst  (pkgarch = x86_64|aarch64)
#   URnetwork-<version>-<arch>.AppImage  (no .zsync)
#
# The heavy lifting happens inside the container: build-arch.sh (mounted in)
# runs the meson build, stages an install tree, and invokes the packaging
# scripts the linux repo ships (linux/packaging/*, linux/app/scripts/*). Those
# scripts are owned by the linux repo (MIGRATION.md workstream B), not by this
# one — build-arch.sh fails loudly, naming the expected path, if one is missing.
#
# Inputs (env):
#   BUILD_HOME   the build server's local build dir (all repos); LINUX_DIR must
#                live under it so the build sees the exact local state run.sh
#                set up
#   LINUX_DIR    path to the linux repo root (app/ + packaging/)
#   SDK_ZIP      path to URnetworkSdkLinux.zip (cgo build output)
#   OUT_DIR      where the artifacts land; stale ones are cleared first
#   VERSION      release version embedded in the artifact names
#   ARCHES       (optional) space-separated, default "amd64 arm64"
#   ROLES        (optional) space-separated subset of "daemon gui", default
#                both. Same knob name and same default as setup.sh, which has
#                always had it. Unset, NOTHING changes: both halves build in
#                one invocation exactly as before.
#
#                A role-scoped invocation MUST be given its OWN OUT_DIR: the
#                stale sweep below clears the WHOLE artifact set, not just this
#                role's, so `ROLES=daemon ...` followed by `ROLES=gui ...` into
#                one OUT_DIR would leave only the AppImage. The sweep is
#                deliberately not role-scoped — it is a guard against a stale
#                artifact reaching the uploader, and narrowing it would weaken
#                the case it exists for.
#
# Optional, forwarded into the container (see build-arch.sh):
#   UR_GLIBC_FLOOR    daemon glibc floor (default 2.35); must match the
#                     `Depends: libc6 (>= x)` in linux/packaging/deb/nfpm.yaml
#   UR_GLIBC_CEILING  the AppImage's own glibc gate (default: UR_GLIBC_FLOOR)
#   UR_REQUIRE_RPM    make a missing/failed .rpm fatal (default false: warn and
#                     carry on, so a bad rpm never costs a standalone build
#                     the .deb, the tarball or the AppImage; run.sh sets it to
#                     true — see build-arch.sh's header)
#   UR_REQUIRE_ARCH_PKG  the same for the Arch .pkg.tar.zst (default false)
#   UR_UNLOCK_DIR     ur-unlock and its four files, <dir>/linux/<arch>/, mounted
#                     at /ur-unlock for the daemon container; unset, its packages
#                     have none
#   UR_REQUIRE_UNLOCK true: a daemon package without ur-unlock is an error
#                     (default false)
#   UR_HELPER_DIR     ur-engine and go-apps/, <dir>/linux/<arch>/, mounted at
#                     /ur-helpers for the gui container; unset, the AppImage has
#                     neither
#   UR_REQUIRE_HELPERS true: an AppImage without them is an error (default false)
#   UR_SKIP_VERIFY=1  build + package only, skip the verification stage
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
: "${BUILD_HOME:?set BUILD_HOME}"
: "${LINUX_DIR:?set LINUX_DIR}"
: "${SDK_ZIP:?set SDK_ZIP}"
: "${OUT_DIR:?set OUT_DIR}"
: "${VERSION:?set VERSION}"
ARCHES="${ARCHES:-amd64 arm64}"

# The release stages every repo under BUILD_HOME; catch a stray path early.
case "$LINUX_DIR" in
  "$BUILD_HOME"/*) ;;
  *)
    echo "ERROR: LINUX_DIR ($LINUX_DIR) must live under BUILD_HOME ($BUILD_HOME)" >&2
    exit 1
    ;;
esac
if [ ! -d "${LINUX_DIR}/app" ]; then
  echo "ERROR: LINUX_DIR ($LINUX_DIR) does not look like the linux repo root (no app/)" >&2
  exit 1
fi

# Two build images per arch, because the two halves cannot share one (see
# Dockerfile.daemon's header): the daemon needs Ubuntu 22.04, whose glibc 2.35
# IS the floor the .deb declares; the GUI needs Ubuntu 24.04, the oldest Ubuntu
# packaging GTK4 + libadwaita.
image_base="urnetwork-linux-builder"
# Defaulted, so the release host's path (run.sh -> build-linux.sh, neither of
# which sets ROLES) is byte-for-byte what it was. Mirrors setup.sh's existing
# `roles="${ROLES:-daemon gui}"` rather than inventing a second spelling.
roles="${ROLES:-daemon gui}"
case "${roles}" in
  *[![:space:]]*) ;;
  *) echo "ERROR: ROLES is empty — it must be a non-empty subset of \"daemon gui\"" >&2; exit 1 ;;
esac
for _role in ${roles}; do
  case "${_role}" in
    daemon|gui) ;;
    *) echo "ERROR: ROLES must be a subset of \"daemon gui\" (got '${_role}' in '${roles}')" >&2; exit 1 ;;
  esac
done
# Word-boundary membership test. Used by the artifact assertions below, which
# have to know which half actually ran.
have_role() { case " ${roles} " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

mkdir -p "${OUT_DIR}"

# Stage the cgo SDK into third_party/urnetwork-sdk/{amd64,arm64}/ (both arches)
# BEFORE mounting: the linux repo is mounted read-only into the container, so
# everything it needs must be in place on the host first.
fetch_deps="${LINUX_DIR}/app/scripts/fetch-deps.sh"
if [ ! -f "${fetch_deps}" ]; then
  echo "ERROR: ${fetch_deps} missing — the linux repo's SDK vendoring script (MIGRATION.md workstream B)" >&2
  exit 1
fi
"${fetch_deps}" "${SDK_ZIP}"

# Clear any stale artifacts of the types we produce, so a partial rebuild can
# never hand old files to the uploader. (Once per run, NOT per arch — the first
# arch's output must survive the second arch's pass.)
# *.flatpak is cleared here even though this script does not build one:
# all/linux/build-flatpak.sh writes into this same OUT_DIR, it runs AFTER this,
# and run.sh's upload glob cannot tell a fresh bundle from last release's.
# *.AppImage.zsync is cleared too although nothing produces one any more: a
# sidecar left by an older checkout must not ride along to the uploader.
rm -f "${OUT_DIR}/"*.deb "${OUT_DIR}/"*.install.tar.gz "${OUT_DIR}/"*.rpm \
    "${OUT_DIR}/"*.pkg.tar.zst "${OUT_DIR}/"*.flatpak \
      "${OUT_DIR}/"*.AppImage "${OUT_DIR}/"*.AppImage.zsync

# ur-unlock is the daemon packages' alone, ur-engine and go-apps the
# AppImage's. A missing one is named here, before the slow image build.
for arch in ${ARCHES}; do
  have_role daemon && [ -n "${UR_UNLOCK_DIR:-}" ] || continue
  if [ ! -s "${UR_UNLOCK_DIR}/linux/${arch}/ur-unlock" ]; then
    echo "ERROR: ${UR_UNLOCK_DIR}/linux/${arch}/ur-unlock is missing — UR_UNLOCK_DIR must hold it for every arch" >&2
    exit 1
  fi
done
for arch in ${ARCHES}; do
  have_role gui && [ -n "${UR_HELPER_DIR:-}" ] || continue
  for name in ur-engine go-apps/go-tool.wasm; do
    if [ ! -s "${UR_HELPER_DIR}/linux/${arch}/${name}" ]; then
      echo "ERROR: ${UR_HELPER_DIR}/linux/${arch}/${name} is missing — UR_HELPER_DIR must hold it for every arch" >&2
      exit 1
    fi
  done
done

for arch in ${ARCHES}; do
  for role in ${roles}; do
    echo ">>> building linux ${role} artifacts for ${arch}"
    # Per-arch, per-role builder image, rebuilt from source for every run.
    docker build --platform "linux/${arch}" \
      --no-cache \
      -f "${here}/Dockerfile.${role}" \
      -t "${image_base}-${role}:${arch}" "${here}"

    # The linux repo is mounted READ-ONLY at /src and copied to a container-local
    # /work by build-arch.sh. The snapcraft-era reason for that copy (craft-parts
    # wrote user.* xattrs that Docker's virtiofs rejects) is gone with snapcraft;
    # the copy is kept because the container runs as root and must never write
    # build junk into the macOS checkout — the ro mount enforces it.
    # bash 3.2 again: never an empty array under set -u
    helper_mount=(-e UR_REQUIRE_UNLOCK -e UR_REQUIRE_HELPERS)
    if [ "${role}" = daemon ] && [ -n "${UR_UNLOCK_DIR:-}" ]; then
      helper_mount+=(-e UR_UNLOCK_DIR=/ur-unlock -v "${UR_UNLOCK_DIR}/linux/${arch}:/ur-unlock:ro")
    fi
    if [ "${role}" = gui ] && [ -n "${UR_HELPER_DIR:-}" ]; then
      helper_mount+=(-e UR_HELPER_DIR=/ur-helpers -v "${UR_HELPER_DIR}/linux/${arch}:/ur-helpers:ro")
    fi
    docker run --rm --platform "linux/${arch}" \
      "${helper_mount[@]}" \
      -v "${LINUX_DIR}:/src:ro" \
      -v "${OUT_DIR}:/out" \
      -v "${here}/build-arch.sh:/build-arch.sh:ro" \
      -v "${here}/verify.sh:/verify.sh:ro" \
      -e ARCH="${arch}" -e VERSION="${VERSION}" -e ROLE="${role}" \
      -e UR_GLIBC_FLOOR -e UR_GLIBC_CEILING -e UR_SKIP_VERIFY \
      -e UR_REQUIRE_RPM -e UR_REQUIRE_ARCH_PKG -e UR_SKIP_TESTS \
      "${image_base}-${role}:${arch}" \
      bash /build-arch.sh
  done

  # build-arch.sh already asserted these in-container; re-check on the host so
  # a mount/copy mishap can never sail through to the uploader.
  #
  # SCOPED TO THE ROLES THIS INVOCATION ACTUALLY RAN. With the default ROLES
  # both halves ran and this is the same four-name list it has always been;
  # with ROLES=daemon the AppImage was never attempted, and demanding it here
  # would fail every role-split leg for a file nothing was asked to build.
  # A space-separated string rather than an array on purpose: the release host
  # runs bash 3.2, where "${empty[@]}" under `set -u` is an unbound-variable
  # error, and these names cannot contain spaces.
  expected=''
  if have_role daemon; then
    expected="${expected} urnetwork-daemon_${VERSION}_${arch}.deb"
    expected="${expected} urnetwork-daemon-${VERSION}-${arch}.install.tar.gz"
  fi
  if have_role gui; then
    # No .AppImage.zsync: the AppImage embeds no update information; the GUI
    # updates through its in-app checker (linux/README.md "Updates").
    expected="${expected} URnetwork-${VERSION}-${arch}.AppImage"
  fi
  for f in ${expected}; do
    if [ ! -f "${OUT_DIR}/${f}" ]; then
      echo "ERROR: expected artifact missing after the ${arch} build: ${OUT_DIR}/${f}" >&2
      echo "       (artifact names are normative — linux/MIGRATION.md 'Artifact filenames')" >&2
      exit 1
    fi
  done

  # The .rpm is checked separately, and is fatal only under UR_REQUIRE_RPM=true:
  # by default build-arch.sh tolerates a failed rpm per artifact so the names
  # above survive it, and failing here would undo that for a standalone build.
  # run.sh sets UR_REQUIRE_RPM=true, so a release stops here instead of
  # shipping without the .rpm.
  case "${arch}" in
    amd64) rpm_arch=x86_64 ;;
    arm64) rpm_arch=aarch64 ;;
    *)     rpm_arch='' ;;
  esac
  rpm_name="urnetwork-daemon-${VERSION}.${rpm_arch}.rpm"
  if ! have_role daemon; then
    : # ROLE=gui only — the .rpm comes out of the daemon container, not this one
  elif [ -n "${rpm_arch}" ] && [ -f "${OUT_DIR}/${rpm_name}" ]; then
    : # present, nothing to say — the summary below lists it
  elif [ "${UR_REQUIRE_RPM:-false}" = true ]; then
    echo "ERROR: no ${rpm_name} after the ${arch} build and UR_REQUIRE_RPM=true" >&2
    exit 1
  else
    echo "WARNING: no .rpm for ${arch} (expected ${rpm_name}) — the release will" >&2
    echo "         ship without it. build-arch.sh logged the reason above;" >&2
    echo "         UR_REQUIRE_RPM=true makes this fatal instead." >&2
  fi

  # Same treatment for the Arch package under UR_REQUIRE_ARCH_PKG, which run.sh
  # also sets to true.
  pkg_name="urnetwork-daemon-${VERSION}-${rpm_arch}.pkg.tar.zst"
  if ! have_role daemon; then
    : # ROLE=gui only — the Arch package comes out of the daemon container too
  elif [ -n "${rpm_arch}" ] && [ -f "${OUT_DIR}/${pkg_name}" ]; then
    : # present
  elif [ "${UR_REQUIRE_ARCH_PKG:-false}" = true ]; then
    echo "ERROR: no ${pkg_name} after the ${arch} build and UR_REQUIRE_ARCH_PKG=true" >&2
    exit 1
  else
    echo "WARNING: no Arch package for ${arch} (expected ${pkg_name}) — the" >&2
    echo "         release will ship without it. build-arch.sh logged the reason;" >&2
    echo "         UR_REQUIRE_ARCH_PKG=true makes this fatal instead." >&2
  fi

  echo ">>> ${arch} artifacts OK"
done

echo ">>> linux artifacts built:"
for f in "${OUT_DIR}"/*.deb "${OUT_DIR}"/*.install.tar.gz "${OUT_DIR}"/*.rpm \
         "${OUT_DIR}"/*.pkg.tar.zst \
         "${OUT_DIR}"/*.AppImage; do
  if [ -f "$f" ]; then echo "    $(basename "$f")"; fi
done
