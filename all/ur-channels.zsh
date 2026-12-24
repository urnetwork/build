#!/usr/bin/env zsh
# Renders ur's v1 package channels from a published release (DESIGN.md §4.18's v1 line, §4.10's
# "winget later"; REPO-M6-01): a Homebrew cask of the notarized bundle for macOS and a formula of the
# .tar.gz for Linux, laid out as a tap's Casks/ and Formula/, and winget's three manifests for the
# portable zip, laid out as microsoft/winget-pkgs' manifests/.
#
#   ur-channels.zsh <version> <release-directory>
#
# A channel only carries a signed release. <release-directory> is what `ur release fetch <release-directory>`
# writes from github.com/urnetwork/sidecar/releases (owner decision 1149). ur checks both of its signatures
# again here (ur-verified-release.zsh) before anything is read from it, and every checksum a channel carries is
# taken from those sums, never from a download: nothing here fetches anything. apt and yum are not v1
# channels: the owner dropped them (plan-REPO-v1-channels, QD-023), and the .deb and .rpm stay direct
# downloads that the same signed sums cover.
#
# UR names the ur program (default: ur on PATH).
# UR_CHANNELS_OUT is where the channels go (default: ${BUILD_OUT:-<build>/out}/ur-channels/<version>),
# replaced whole when they render and left as it was on a refusal. Publishing them is the owner's
# (EXT-8): this pushes nothing and opens nothing.
#
# exit: 0 rendered; 1 refused; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

ur_channels_die () {
    print -u2 -- "ur-channels: $*"
    exit 1
}

(( $# == 2 )) || { print -u2 -- "usage: ur-channels.zsh <version> <release-directory>"; exit 64 }
version="$1"
release="$2"
here="${0:A:h}"
out="${UR_CHANNELS_OUT:-${BUILD_OUT:-${here:h}/out}/ur-channels/$version}"

[[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || ur_channels_die "$version is not a release version yyyy.m.d-code"
source "$here/ur-verified-release.zsh" || exit 1

work=$(mktemp -d) || exit 1
staging="$out.rendering.$$"
trap 'rm -rf "$work" "$staging"' EXIT

ur_verified_release "$release" "$work/release" ||
    ur_channels_die "no signed release is in $release: only a published release has channels"

# the one well-formed line the signed sums hold for a name
ur_channels_sum () {
    local sum
    sum=$(awk -v name="$1" '
        $2 == name { count++; if (NF == 2 && length($1) == 64 && $1 !~ /[^0-9a-f]/) sum = $1 }
        END { if (count == 1 && sum != "") print sum }' "$work/release/SHA256SUMS")
    [[ -n "$sum" ]] || ur_channels_die "ur $version's signed SHA256SUMS lists no one $1"
    print -r -- "$sum"
}

typeset -A values
values[VERSION]="$version"
for os arch in darwin amd64 darwin arm64 linux amd64 linux arm64; do
    values[SHA256_${(U)os}_${(U)arch}]=$(ur_channels_sum "ur-$version-$os-$arch.tar.gz") || exit 1
done
# winget-pkgs writes a hash in capitals
for arch in amd64 arm64; do
    sum=$(ur_channels_sum "ur-$version-windows-$arch.zip") || exit 1
    values[SHA256_WINDOWS_${(U)arch}]=${(U)sum}
done

# a template with its @NAME@ placeholders filled, refusing one this script does not fill
ur_channels_render () {
    local template="$1" output="$2" text name
    text=$(<"$template") || exit 1
    for name in ${(k)values}; do
        text=${text//"@$name@"/$values[$name]}
    done
    print -r -- "$text" | grep -q '@[A-Z0-9_][A-Z0-9_]*@' && ur_channels_die "$template holds a placeholder nothing fills"
    mkdir -p "${output:h}" && print -r -- "$text" > "$output" || exit 1
}

winget="winget/manifests/u/URnetwork/ur/$version"
rm -rf "$staging"
ur_channels_render "$here/ur/homebrew/ur.cask.rb.tmpl" "$staging/homebrew/Casks/ur.rb"
ur_channels_render "$here/ur/homebrew/ur.formula.rb.tmpl" "$staging/homebrew/Formula/ur.rb"
ur_channels_render "$here/ur/winget/ur.installer.yaml.tmpl" "$staging/$winget/URnetwork.ur.installer.yaml"
ur_channels_render "$here/ur/winget/ur.locale.yaml.tmpl" "$staging/$winget/URnetwork.ur.locale.en-US.yaml"
ur_channels_render "$here/ur/winget/ur.version.yaml.tmpl" "$staging/$winget/URnetwork.ur.yaml"

rm -rf "$out" && mv "$staging" "$out" || ur_channels_die "cannot move the channels into $out"
print -r -- "rendered ur $version's channels from its signed SHA256SUMS into $out:"
for file in "$out"/**/*(.N); do
    print -r -- "  ${file#$out/}"
done
print -r -- "owner: commit homebrew/ to the tap repository and submit $winget to microsoft/winget-pkgs (EXT-8)"
