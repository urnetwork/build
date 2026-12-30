#!/usr/bin/env bash
# ur's packages on their distributions (REPO-M1-03): each amd64 package installs with no network on
# ubuntu 22.04 and 24.04, fedora and archlinux, `ur --version` runs, git-remote-ur resolves to
# /usr/bin/ur, and a removal leaves nothing behind. --network none, so a package that needs a fetch
# fails here rather than on a person's machine. Each container is named sidecar-test-ur-smoke-<distro>
# and removed after.
#
#   distro-smoke.sh <out-dir> <EXTERNAL_WARP_VERSION>
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

[ "$#" -eq 2 ] || { echo "usage: distro-smoke.sh <out-dir> <version>" >&2; exit 64; }
out_dir="$1"
version="$2"

smoke() {
  local distro="$1" image="$2" package="$3" install="$4" remove="$5"
  [ -s "$out_dir/$package" ] || { echo "ERROR: no $package in $out_dir" >&2; exit 1; }
  echo ">>> $package on $distro"
  docker run --rm --network none --platform linux/amd64 --name "sidecar-test-ur-smoke-$distro" \
    -v "$out_dir/$package:/pkg/$package:ro" "$image" sh -euc "
      $install /pkg/$package
      ur --version
      for cmd in ur git-remote-ur git-credential-ur; do
        test \"\$(readlink -f \"\$(command -v \$cmd)\")\" = /usr/lib/ur/$version/ur
      done
      test -x /usr/lib/ur/$version/ur-engine
      # ur tun's helper, whose units nothing has switched on
      test -x /usr/libexec/urnetwork/ur-tun-helper
      test -s /usr/lib/systemd/system/ur-tun-helper@.socket
      test -s /usr/lib/systemd/system/ur-tun-helper@.service
      if ls /etc/systemd/system/*.wants/ur-tun-helper@* 2>/dev/null; then exit 1; fi
      # the engine's library lies beside it, and the distribution has everything that it links to
      for library in /usr/lib/ur/$version/*.so; do
        test -s \"\$library\"
        ldd \"\$library\" > /tmp/links
        if grep 'not found' /tmp/links; then exit 1; fi
      done
      # a folder that isn't there: a ur with the compiler of Go apps inside answers about the folder
      if ur go build /no-such-folder 2>&1 | grep 'came without the Go compiler'; then exit 1; fi
      $remove
      for path in /usr/lib/ur /usr/bin/ur /usr/bin/git-credential-ur /usr/bin/git-remote-ur /usr/share/doc/ur \
        /usr/libexec/urnetwork /usr/lib/systemd/system/ur-tun-helper@.socket /usr/lib/systemd/system/ur-tun-helper@.service; do
        if [ -e \"\$path\" ] || [ -L \"\$path\" ]; then echo \"\$path is left after the removal\" >&2; exit 1; fi
      done
    "
}

smoke ubuntu-22.04 ubuntu:22.04 "ur_${version}_amd64.deb" "dpkg -i" "dpkg --purge ur"
smoke ubuntu-24.04 ubuntu:24.04 "ur_${version}_amd64.deb" "dpkg -i" "dpkg --purge ur"
smoke fedora fedora:latest "ur-${version}.x86_64.rpm" "rpm -i" "rpm -e ur"
smoke archlinux archlinux:latest "ur-${version}-x86_64.pkg.tar.zst" "pacman -U --noconfirm" "pacman -R --noconfirm ur"
echo ">>> ur's packages install, run and remove cleanly on four distributions"
