#!/usr/bin/env bash
# Per-arch build + package + verify step for the URnetwork Linux app. Runs
# inside the urnetwork-linux-builder-<role> container (root; one image per role,
# below), invoked by build.sh:
#
#   /src     the linux repo root (app/ + packaging/), mounted READ-ONLY
#   /out     OUT_DIR, writable — the release artifacts land here
#   ARCH     amd64 | arm64 (equals the container arch)
#   VERSION  release version, e.g. 2026.7.6-985989570
#   ROLE     daemon | gui — which half to build and package
#
# TWO IMAGES, ONE SCRIPT. The halves cannot share a build image:
#   ROLE=daemon runs on Ubuntu 22.04 (Dockerfile.daemon), whose glibc 2.35 IS
#     the floor nfpm.yaml declares. -Dgui=disabled; produces the .deb, the
#     install tarball, the .rpm and the Arch package. 22.04 has no
#     libgtkmm-4.0 at all.
#   ROLE=gui runs on Ubuntu 24.04 (Dockerfile.gui), the oldest Ubuntu with
#     GTK4 + libadwaita. -Dgui=enabled; produces the AppImage.
# Measured 2026-08-05 (arm64): a daemon built on 24.04 references GLIBC_2.38,
# so a single-image build cannot honestly declare the 2.35 floor — the app's
# `glibc-floor` meson test fails it, which is the gate working.
#
# Flow: copy /src to a writable /work (the container runs as root and must
# never write into the macOS checkout — the ro mount enforces it), meson build
# + test + install into a staging tree, invoke the linux repo's packaging
# scripts, then run verify.sh against the artifacts.
#
# The packaging scripts are owned by the linux repo (linux/MIGRATION.md
# workstream B); this script only calls them, with this env contract:
#
#   VERSION      release version (the artifact names embed it)
#   ARCH         amd64 | arm64
#   STAGING_DIR  the `meson install --destdir` tree (usr/... layout)
#   OUT_DIR      where the artifact must be written (= /out)
#   APP_DIR      the app source dir (/work/app) — packaging/lib/common.sh
#                resolves APP_PACKAGING_DIR from it
#   SDK_DIR      the vendored cgo SDK slice for ARCH
#   UR_UNLOCK_DIR  ur-unlock and its four files for ARCH (/ur-unlock, mounted
#                read-only), which the daemon packages carry; unset for none
#   UR_REQUIRE_UNLOCK  true: a daemon package without it is an error
#   UR_HELPER_DIR  ur-engine and go-apps/ for ARCH (/ur-helpers, mounted
#                read-only), which the AppImage carries; unset for none
#   UR_REQUIRE_HELPERS  true: an AppImage without them is an error
#
# Each script produces its NORMATIVE artifact name in OUT_DIR
# (linux/MIGRATION.md "Artifact filenames" — the pipeline greps for these):
#   make-deb.sh             -> urnetwork-daemon_<version>_<arch>.deb          (ROLE=daemon)
#   make-install-tarball.sh -> urnetwork-daemon-<version>-<arch>.install.tar.gz (ROLE=daemon)
#   make-rpm.sh             -> urnetwork-daemon-<version>.<rpmarch>.rpm       (ROLE=daemon)
#   make-arch.sh            -> urnetwork-daemon-<version>-<pkgarch>.pkg.tar.zst (ROLE=daemon)
#   make-appimage.sh        -> URnetwork-<version>-<arch>.AppImage            (ROLE=gui)
# The AppImage has no .zsync sidecar: it embeds no update information.
#
# The .rpm and the Arch package are the names that do not carry ${ARCH}
# verbatim: rpm and pacman have their own arch spelling, so <rpmarch> and
# <pkgarch> are x86_64/aarch64 while the asset arch stays Debian-spelled
# (amd64/arm64) everywhere else. The names are still exact, not globs:
# make-rpm.sh and make-arch.sh emit their canonical names only under
# UR_RPM_CANONICAL_NAME=1 and UR_ARCH_CANONICAL_NAME=1, which this pipeline
# never sets.
#
# Env knobs:
#   UR_GLIBC_FLOOR    daemon glibc floor asserted by meson's `glibc-floor` test
#                     (default 2.35). MUST equal the `Depends: libc6 (>= x)` in
#                     linux/packaging/deb/nfpm.yaml — nothing else couples that
#                     hand-written dependency to reality.
#   UR_GLIBC_CEILING  the AppImage's own glibc gate (default 2.39, the GUI
#                     image's glibc). Higher than the daemon's floor ON PURPOSE
#                     and unavoidably: the GUI needs GTK4, which the floor
#                     distro does not package, and the AppImage host-provides
#                     glibc per the excludelist. So the GUI requires a 24.04+
#                     host while the daemon runs on 22.04.
#   UR_REQUIRE_RPM    make a missing or failed .rpm fatal (default false: warn
#                     and carry on). The default is for standalone builds,
#                     where a broken newer package must not cost the build
#                     the artifacts it does have. run.sh sets this and
#                     UR_REQUIRE_ARCH_PKG to true, and stops the release on
#                     a failed build before any upload (error_trap), so a
#                     release never ships without either package. The
#                     tolerance is per artifact, and the .rpm runs
#                     only after the contract artifacts are already on disk.
#                     Set true to gate the release on it, as run.sh does.
#   UR_REQUIRE_ARCH_PKG  same for the Arch .pkg.tar.zst, same default (false),
#                     for the same reason. With either knob, a failed package
#                     never reaches /out: see build_optional_package.
#   UR_SKIP_TESTS=1   omit unit-test compilation/execution; package installable targets only
#   UR_SKIP_VERIFY=1  build + package only, skip verify.sh
#   UR_CONTAINER_ROOT for the build repo's tests only (all/linux_build_arch_test.go):
#                     a scratch directory standing in for the container's /,
#                     so /src, /out, /work and /verify.sh resolve under it.
#                     build.sh never sets it.
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

: "${ARCH:?set ARCH (amd64|arm64)}"
: "${VERSION:?set VERSION}"
: "${ROLE:?set ROLE (daemon|gui)}"
case "${ROLE}" in daemon|gui) ;; *) echo "ERROR: ROLE must be daemon or gui (got '${ROLE}')" >&2; exit 1 ;; esac
UR_SKIP_TESTS="${UR_SKIP_TESTS:-0}"
case "${UR_SKIP_TESTS}" in 0|1) ;; *) echo "ERROR: UR_SKIP_TESTS must be 0 or 1" >&2; exit 1 ;; esac
root="${UR_CONTAINER_ROOT:-}"
src="${root}/src"
out="${root}/out"
[ -d "${src}/app" ] || { echo "ERROR: ${src} is not the linux repo root (no app/) — check build.sh's -v mount" >&2; exit 1; }
[ -d "${out}" ] || { echo "ERROR: ${out} not mounted — check build.sh's -v mount" >&2; exit 1; }

work="${root}/work"
app="${work}/app"
UR_GLIBC_FLOOR="${UR_GLIBC_FLOOR:-2.35}"
UR_GLIBC_CEILING="${UR_GLIBC_CEILING:-2.39}"

echo ">>> [${ARCH}] copying ${src} -> ${work} (the ${src} mount stays read-only)"
mkdir -p "${work}"
cp -a "${src}/." "${work}/"
rm -rf "${work}/.git"

# Resolve the linux repo's packaging entry points BEFORE the (slow, possibly
# qemu-emulated) meson build, so a missing script fails in seconds rather than
# after minutes of compiling. These paths are pinned by MIGRATION.md
# (workstream B owns linux/packaging/**).
deb_script="${work}/packaging/make-deb.sh"
tarball_script="${work}/packaging/make-install-tarball.sh"
rpm_script="${work}/packaging/make-rpm.sh"
arch_script="${work}/packaging/make-arch.sh"
appimage_script="${work}/packaging/make-appimage.sh"
if [ "${ROLE}" = daemon ]; then
  need_scripts=("${deb_script}" "${tarball_script}")
  # rpm's own arch spelling — see the note in the header. Mapped here rather
  # than at the call site so an unusable ARCH fails before the meson build.
  case "${ARCH}" in
    amd64) rpm_arch=x86_64; pkg_arch=x86_64 ;;
    arm64) rpm_arch=aarch64; pkg_arch=aarch64 ;;
    *) echo "ERROR: ARCH must be amd64 or arm64 (got '${ARCH}')" >&2; exit 1 ;;
  esac
else
  need_scripts=("${appimage_script}")
fi
missing=()
for s in "${need_scripts[@]}"; do
  [ -f "${s}" ] || missing+=("${s#"${work}"/}")
done
if [ "${#missing[@]}" -gt 0 ]; then
  {
    echo "ERROR: the linux repo is missing packaging scripts this pipeline invokes:"
    printf '         %s\n' "${missing[@]}"
    echo "       They are owned by the linux repo (linux/MIGRATION.md workstream B)."
    echo "       build/all/linux/build-arch.sh invokes them with VERSION, ARCH,"
    echo "       STAGING_DIR, OUT_DIR, APP_DIR, SDK_DIR in the environment and requires"
    echo "       the normative artifact names in OUT_DIR."
  } >&2
  exit 1
fi

# make-rpm.sh is preflighted too — knowing in seconds beats finding out after a
# qemu-emulated meson build — but softly, unlike the ones above. It is newer
# than they are, so a checkout that predates it must still be able to produce
# the artifacts it does have in a standalone build; a release sets
# UR_REQUIRE_RPM=true and stops here instead (see the header).
build_rpm=1
if [ "${ROLE}" = daemon ] && [ ! -f "${rpm_script}" ]; then
  if [ "${UR_REQUIRE_RPM:-false}" = true ]; then
    {
      echo "ERROR: ${rpm_script#"${work}"/} is missing and UR_REQUIRE_RPM=true."
      echo "       It is owned by the linux repo (linux/MIGRATION.md workstream B),"
      echo "       same as the scripts checked above."
    } >&2
    exit 1
  fi
  build_rpm=0
  echo "WARN: [${ARCH}] packaging/make-rpm.sh is absent — this build produces no .rpm." >&2
  echo "      Set UR_REQUIRE_RPM=true to make that fatal instead." >&2
fi

# Same shape for the Arch package: newer still than make-rpm.sh, so a checkout
# that predates it must keep producing everything else.
build_arch_pkg=1
if [ "${ROLE}" = daemon ] && [ ! -f "${arch_script}" ]; then
  if [ "${UR_REQUIRE_ARCH_PKG:-false}" = true ]; then
    {
      echo "ERROR: ${arch_script#"${work}"/} is missing and UR_REQUIRE_ARCH_PKG=true."
      echo "       It is owned by the linux repo, same as the scripts checked above."
    } >&2
    exit 1
  fi
  build_arch_pkg=0
  echo "WARN: [${ARCH}] packaging/make-arch.sh is absent — this build produces no .pkg.tar.zst." >&2
  echo "      Set UR_REQUIRE_ARCH_PKG=true to make that fatal instead." >&2
fi

# The vendored cgo SDK slice for this arch (staged on the host by
# app/scripts/fetch-deps.sh before the ro mount).
sdk_dir="${app}/third_party/urnetwork-sdk/${ARCH}"
if [ ! -f "${sdk_dir}/libURnetworkSdk.so" ]; then
  echo "ERROR: ${sdk_dir}/libURnetworkSdk.so missing — build.sh runs app/scripts/fetch-deps.sh on the host first" >&2
  exit 1
fi

builddir="${work}/build-${ARCH}"
staging="${work}/staging-${ARCH}"

# -Dgui: the feature defaults to `auto`, which SILENTLY skips urnetwork-gui
#   when gtkmm/libadwaita are absent — producing no AppImage with no error.
#   `enabled` on the GUI image makes a missing toolkit a hard failure;
#   `disabled` on the daemon image (22.04, no GTK4 packaged) is explicit
#   rather than accidental.
# -Dapp_version: compiled in as UR_APP_VERSION — what urnetworkd reports as
#   daemon_version in the control hello (the value the GUI's "daemon out of
#   date" state names). Without it every release would report the 0.0.0
#   sentinel and the skew check would be useless.
# Each image asserts the floor of the artifact IT ships. The GUI image also
# links a urnetworkd as a side effect (both targets are in one meson project),
# but that binary is discarded — only the 22.04 daemon image's copy is
# packaged — so gating the GUI image at the daemon's 2.35 floor would fail on a
# throwaway. Gate it at the AppImage's own ceiling instead.
# -Ddistribution: compiled in as UR_DISTRIBUTION, the distribution the
#   binaries report in their client info (the sdk's ClientDistribution values,
#   linux app/meson_options.txt). The GUI image's urnetwork-gui ships only in
#   the AppImage, so it is linux_appimage. The daemon image's one build goes
#   into the .deb, the tarball, the .rpm and the Arch package, so its package
#   is not known: linux. Passed only when the checkout declares the option, as
#   an older checkout's meson refuses an unknown -D.
if [ "${ROLE}" = gui ]; then
  gui_opt=enabled
  glibc_gate="${UR_GLIBC_CEILING}"
  distribution=linux_appimage
else
  gui_opt=disabled
  glibc_gate="${UR_GLIBC_FLOOR}"
  distribution=linux
fi
distribution_opts=()
if grep -q "^option('distribution'" "${app}/meson_options.txt" 2>/dev/null; then
  distribution_opts=(-Ddistribution="${distribution}")
else
  distribution='(the checkout has no distribution option)'
fi
echo ">>> [${ARCH}/${ROLE}] meson build (gui=${gui_opt}, app_version=${VERSION}, distribution=${distribution}, glibc_floor=${glibc_gate})"
meson setup "${builddir}" "${app}" \
  --prefix=/usr --buildtype=release \
  -Dsdk_arch="${ARCH}" \
  -Dgui="${gui_opt}" \
  -Dapp_version="${VERSION}" \
  ${distribution_opts[@]+"${distribution_opts[@]}"} \
  -Dglibc_floor="${glibc_gate}"
if [ "${UR_SKIP_TESTS}" = 1 ]; then
  echo ">>> [${ARCH}/${ROLE}] unit tests omitted by explicit UR_SKIP_TESTS=1"
  # Include installed translation/resource targets as well as binaries.
  # Selecting just executables would leave files missing at install time.
  meson introspect --targets "${builddir}" >"${builddir}/installable-targets.json"
  python3 -c 'import json,sys; data=json.load(open(sys.argv[1])); print("\n".join(t["name"] for t in data if t.get("installed")))' \
    "${builddir}/installable-targets.json" >"${builddir}/installable-targets.txt"
  targets=()
  while IFS= read -r target; do
    [ -n "${target}" ] && targets+=("${target}")
  done <"${builddir}/installable-targets.txt"
  [ "${#targets[@]}" -gt 0 ] || { echo "ERROR: no installable meson targets" >&2; exit 1; }
  meson compile -C "${builddir}" "${targets[@]}"
  DESTDIR="${staging}" meson install -C "${builddir}" --no-rebuild
else
  meson compile -C "${builddir}"

  # The unit tests plus the `glibc-floor` gate, which asserts the built daemon
  # references no glibc symbol above the floor the .deb declares. A failure here
  # is real: the package would install on an older release and then fail to exec.
  echo ">>> [${ARCH}/${ROLE}] meson test"
  if ! meson test -C "${builddir}"; then
    # Meson's console excerpt can omit the assertion. The container's log
    # disappears on exit, so copy its complete contents to the release log.
    test_log="${builddir}/meson-logs/testlog.txt"
    if [ -s "${test_log}" ]; then
      echo ">>> [${ARCH}/${ROLE}] full Meson test log" >&2
      cat "${test_log}" >&2
    fi
    {
      echo "ERROR: meson test failed for ${ARCH}/${ROLE} — see the log above."
      echo "       If it is the glibc-floor gate on ROLE=daemon: this image's glibc is newer"
      echo "       than the declared floor (${glibc_gate}), so the .deb's 'Depends: libc6 (>= …)'"
      echo "       would be a lie. Keep the daemon on the image whose glibc IS that floor"
      echo "       (Dockerfile.daemon = Ubuntu 22.04), or raise the floor in BOTH the gate"
      echo "       and linux/packaging/deb/nfpm.yaml."
    } >&2
    exit 1
  fi
  DESTDIR="${staging}" meson install -C "${builddir}"
fi

# The daemon package ships the SDK .so at /usr/lib/urnetwork/libURnetworkSdk.so
# (normative — MIGRATION.md installed paths). Stage it if meson did not.
if [ -z "$(find "${staging}" -name 'libURnetworkSdk.so' -print -quit)" ]; then
  echo ">>> [${ARCH}] staging the SDK .so into the install tree (meson did not)"
  install -Dm755 "${sdk_dir}/libURnetworkSdk.so" "${staging}/usr/lib/urnetwork/libURnetworkSdk.so"
fi

# meson's i18n module SILENTLY skips the gettext catalogs when msgfmt is
# missing. The image bakes gettext in, but keep the tripwire — an english-only
# release would otherwise ship without any error to notice.
if [ -z "$(find "${staging}" -name '*.mo' -print -quit)" ]; then
  echo "WARN: [${ARCH}] no compiled locale catalogs (*.mo) in the staging tree — english-only build?" >&2
fi

# --- invoke the linux repo's packaging scripts (env contract in the header) ---
export VERSION ARCH
export STAGING_DIR="${staging}"
export OUT_DIR="${out}"
export APP_DIR="${app}"
export SDK_DIR="${sdk_dir}"
export UR_GLIBC_CEILING
export UR_REQUIRE_UNLOCK="${UR_REQUIRE_UNLOCK:-false}"
[ -z "${UR_UNLOCK_DIR:-}" ] || export UR_UNLOCK_DIR="${root}${UR_UNLOCK_DIR}"
export UR_REQUIRE_HELPERS="${UR_REQUIRE_HELPERS:-false}"
[ -z "${UR_HELPER_DIR:-}" ] || export UR_HELPER_DIR="${root}${UR_HELPER_DIR}"

expect_artifact() {
  local name="$1" label="$2"
  if [ ! -f "${out}/${name}" ]; then
    echo "ERROR: the ${label} script ran but did not produce ${name} in OUT_DIR (${out})." >&2
    echo "       The artifact names are normative — linux/MIGRATION.md 'Artifact filenames'." >&2
    exit 1
  fi
  echo ">>> [${ARCH}] ${name}"
}

# build_optional_package <script> <artifact> — run a packaging script whose
# failure this build may tolerate (make-rpm.sh, make-arch.sh), and set
# package_problem to why it produced no <artifact>, or to '' when it did. The
# script writes into a scratch OUT_DIR under /work, which is also its cwd, and
# what it wrote moves to /out only when it exited 0 and wrote <artifact>. So a
# package that failed its own payload check, or one written under another name,
# never reaches /out, where build.sh and run.sh pick up every *.rpm and
# *.pkg.tar.zst.
build_optional_package() {
  local script="$1" name="$2" scratch
  scratch="${work}/out-$(basename "${script}" .sh)"
  mkdir -p "${scratch}"
  if ! (cd "${scratch}" && OUT_DIR="${scratch}" bash "${script}"); then
    package_problem="$(basename "${script}") failed"
  elif [ ! -f "${scratch}/${name}" ]; then
    package_problem="$(basename "${script}") reported success but wrote no ${name}"
  else
    package_problem=''
    mv -f "${scratch}"/* "${out}/"
    echo ">>> [${ARCH}] ${name}"
  fi
}

# Run the packaging scripts with the CWD set to OUT_DIR. Historically
# load-bearing for the AppImage: appimagetool wrote its .zsync into the
# CURRENT WORKING DIRECTORY, not next to the output AppImage (verified against
# appimagetool continuous build 295). The AppImage no longer embeds update
# information, so no .zsync is produced (the GUI updates through its in-app
# checker, linux/README.md "Updates"); the cwd stays here because anything
# else appimagetool drops relative to cwd belongs in /out too, and make-deb.sh
# and make-install-tarball.sh are cwd-independent (they cd in subshells).
# make-rpm.sh and make-arch.sh run in their own scratch OUT_DIR instead, which
# is their cwd as well (build_optional_package).
cd "${out}"

if [ "${ROLE}" = daemon ]; then
  echo ">>> [${ARCH}] daemon .deb: ${deb_script}"
  bash "${deb_script}"
  expect_artifact "urnetwork-daemon_${VERSION}_${ARCH}.deb" "daemon .deb"

  echo ">>> [${ARCH}] daemon install tarball: ${tarball_script}"
  bash "${tarball_script}"
  expect_artifact "urnetwork-daemon-${VERSION}-${ARCH}.install.tar.gz" "daemon install tarball"

  # The .rpm goes LAST, and the order is load-bearing rather than cosmetic: the
  # .deb and the tarball are release contracts and are already on disk by the
  # time the tolerated step runs, so a bad rpm can never cost them. All three
  # come out of ONE assemble_daemon_root() call on ONE staging tree, which is
  # also why the .rpm belongs in this container and not in one of its own —
  # three packages built from one install tree cannot ship different daemons.
  # An .rpm that make-rpm.sh wrote and then failed (its payload check runs after
  # nfpm writes the file) stays in the scratch directory, so continuing without
  # the .rpm leaves none in /out.
  if [ "${build_rpm}" = 0 ]; then
    echo "WARN: [${ARCH}] skipping the daemon .rpm — make-rpm.sh is absent (see the preflight)" >&2
  else
    echo ">>> [${ARCH}] daemon .rpm: ${rpm_script}"
    rpm_name="urnetwork-daemon-${VERSION}.${rpm_arch}.rpm"
    build_optional_package "${rpm_script}" "${rpm_name}"
    if [ -n "${package_problem}" ]; then
      if [ "${UR_REQUIRE_RPM:-false}" = true ]; then
        echo "ERROR: [${ARCH}] ${package_problem} — UR_REQUIRE_RPM=true" >&2
        exit 1
      fi
      echo "WARN: [${ARCH}] ${package_problem}" >&2
      echo "      The other daemon artifacts are already built; continuing without the .rpm." >&2
      echo "      Set UR_REQUIRE_RPM=true to gate the release on it instead." >&2
    fi
  fi

  # The Arch package runs LAST for the same reason the .rpm runs late: the .deb
  # and the tarball are the contracted artifacts, and a failure in a newer
  # package must never cost them. nfpm is already installed for the .deb, and
  # this is a third packager over the SAME assemble_daemon_root() staging tree,
  # so all three daemon packages necessarily ship identical content. A package
  # that make-arch.sh wrote and then failed stays out of /out, as for the .rpm.
  if [ "${build_arch_pkg}" = 0 ]; then
    echo "WARN: [${ARCH}] skipping the Arch package — make-arch.sh is absent (see the preflight)" >&2
  else
    echo ">>> [${ARCH}] daemon .pkg.tar.zst: ${arch_script}"
    pkg_name="urnetwork-daemon-${VERSION}-${pkg_arch}.pkg.tar.zst"
    build_optional_package "${arch_script}" "${pkg_name}"
    if [ -n "${package_problem}" ]; then
      if [ "${UR_REQUIRE_ARCH_PKG:-false}" = true ]; then
        echo "ERROR: [${ARCH}] ${package_problem} — UR_REQUIRE_ARCH_PKG=true" >&2
        exit 1
      fi
      echo "WARN: [${ARCH}] ${package_problem}" >&2
      echo "      The other daemon artifacts are already built; continuing without it." >&2
      echo "      Set UR_REQUIRE_ARCH_PKG=true to gate the release on it instead." >&2
    fi
  fi
else
  echo ">>> [${ARCH}] GUI AppImage: ${appimage_script}"
  bash "${appimage_script}"
  expect_artifact "URnetwork-${VERSION}-${ARCH}.AppImage" "GUI AppImage"
  # No .zsync: the AppImage embeds no update information (the in-app
  # UpdateChecker is the update channel), so appimagetool emits no sidecar.
  if [ -f "${out}/URnetwork-${VERSION}-${ARCH}.AppImage.zsync" ]; then
    echo "ERROR: a .AppImage.zsync was produced -- make-appimage.sh must not embed update information" >&2
    exit 1
  fi
fi

# --- verification: prove the artifacts work, not just that they exist --------
if [ "${UR_SKIP_VERIFY:-0}" = 1 ]; then
  echo ">>> [${ARCH}/${ROLE}] UR_SKIP_VERIFY=1 — skipping verify.sh"
elif [ -f "${root}/verify.sh" ]; then
  echo ">>> [${ARCH}/${ROLE}] verifying artifacts"
  ROLE="${ROLE}" bash "${root}/verify.sh"
else
  echo "ERROR: ${root}/verify.sh not mounted — build.sh must mount it (or set UR_SKIP_VERIFY=1)" >&2
  exit 1
fi

echo ">>> [${ARCH}/${ROLE}] done"
