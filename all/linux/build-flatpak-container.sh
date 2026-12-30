#!/usr/bin/env bash
# In-container half of build-flatpak.sh. The source is deliberately mounted
# read-only at /src; copy it to ephemeral /work before flatpak-builder writes
# its build tree and stamped manifest.
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

: "${VERSION:?set VERSION}"
: "${ARCH:?set ARCH}"
RUNTIME_VERSION="${RUNTIME_VERSION:-49}"

case "${ARCH}" in
  amd64|arm64) ;;
  *) echo "ERROR: ARCH must be amd64 or arm64 (got '${ARCH}')" >&2; exit 1 ;;
esac

for path in \
  /src/packaging/make-flatpak.sh \
  /src/packaging/flatpak/com.bringyour.network.yml \
  "/src/app/third_party/urnetwork-sdk/${ARCH}/libURnetworkSdk.so"; do
  [ -f "${path}" ] || { echo "ERROR: required Flatpak input missing: ${path}" >&2; exit 1; }
done

command -v flatpak >/dev/null
command -v flatpak-builder >/dev/null
command -v eu-strip >/dev/null

echo ">>> [${ARCH}/flatpak] toolchain: $(flatpak --version); $(flatpak-builder --version)"
echo ">>> [${ARCH}/flatpak] ensuring GNOME runtime + SDK ${RUNTIME_VERSION} (cached in a Docker volume)"
flatpak install -y --noninteractive --system flathub \
  "org.gnome.Platform//${RUNTIME_VERSION}" \
  "org.gnome.Sdk//${RUNTIME_VERSION}"

# Keep the flatpak-builder state and target on this same ephemeral filesystem.
# flatpak-builder hard-links between them and rejects a separately mounted
# cache volume. The expensive GNOME runtime remains cached in /var/lib/flatpak;
# everything under /work is deliberately thrown away with the container.
mkdir -p /work/linux /out
cp -a /src/. /work/linux/
# A release checkout is a git submodule, whose .git file points outside /src.
# The target is mounted read-only and that pointer is meaningless after the
# copy, so remove only the copied metadata file to avoid noisy git probes.
[ ! -f /work/linux/.git ] || rm -f /work/linux/.git

cd /work/linux
VERSION="${VERSION}" \
ARCH="${ARCH}" \
RUNTIME_VERSION="${RUNTIME_VERSION}" \
OUT_DIR=/out \
UR_HELPER_DIR="${UR_HELPER_DIR:-}" \
UR_REQUIRE_HELPERS="${UR_REQUIRE_HELPERS:-false}" \
  bash packaging/make-flatpak.sh --bundle

# The app runs the sidecar in its own process, so its Flatpak holds no ur and no native Go compiler, and ur-engine and
# go-apps in /app/lib/urnetwork alone (verify.sh's no_ur says so of the other packages). Read from the folder the bundle
# was made of, which make-flatpak.sh leaves. A folder ur is Urdu's.
refuse() {
  rm -f "/out/URnetwork-${VERSION}-${ARCH}.flatpak"
  echo "ERROR: $*" >&2
  exit 1
}
[ -d build-flatpak/files ] || refuse "make-flatpak.sh left no build-flatpak/files to check"
place=build-flatpak/files/lib/urnetwork
found="$(find build-flatpak/files ! -type d \( -name ur -o -name ur-go-tool -o \( -name ur-engine -o -path '*/go-apps/*' \) ! -path "${place}/*" \) -print)"
[ -z "${found}" ] || refuse "the Flatpak holds what it must not: ${found}"
if [ -n "${UR_HELPER_DIR:-}" ]; then
  [ -x "${place}/ur-engine" ] || refuse "the Flatpak has no ur-engine in /app/lib/urnetwork"
  for file in "${UR_HELPER_DIR}"/*.so; do
    cmp "${file}" "${place}/${file##*/}" || refuse "the Flatpak's ${file##*/} is not the one it was given"
  done
  diff -r "${UR_HELPER_DIR}/go-apps" "${place}/go-apps" || refuse "the Flatpak's go-apps is not the one it was given"
fi
