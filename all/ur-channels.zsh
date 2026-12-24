#!/usr/bin/env zsh
# Renders ur's v1 package channels from a published release (DESIGN.md §4.18's v1 line, §4.10's
# "winget later"; REPO-M6-01): a Homebrew cask of the notarized bundle for macOS and a formula of the
# .tar.gz for Linux, laid out as a tap's Casks/ and Formula/, and winget's three manifests for the
# portable zip, laid out as microsoft/winget-pkgs' manifests/.
#
#   ur-channels.zsh <version> <release-directory>
#
# A channel only carries a signed release. <release-directory> holds the release's SHA256SUMS,
# SHA256SUMS.sig and SHA256SUMS.mldsa, as `ur release fetch <release-directory>` writes them from
# github.com/urnetwork/sidecar/releases (owner decision 1149). Both signatures are verified here too,
# the RSA-4096 one against RELEASE-KEY.pub and the ML-DSA-87 one against RELEASE-KEY.mldsa (owner
# decision 822), before anything is read from them, and every checksum a channel carries is taken from those sums, never
# from a download: nothing here fetches anything. apt and yum are not v1 channels: the owner dropped
# them (plan-REPO-v1-channels, QD-023), and the .deb and .rpm stay direct downloads that the same
# signed sums cover.
#
# UR_RELEASE_KEY and UR_RELEASE_KEY_MLDSA name the published keys and UR_SIGN the ur-sign program, as
# for ur-promote.zsh (default: the sidecar checkout's RELEASE-KEY.pub and RELEASE-KEY.mldsa beside this
# build checkout).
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
script_root="${0:A:h:h:h}"
release_key="${UR_RELEASE_KEY:-$script_root/sidecar/RELEASE-KEY.pub}"
release_key_mldsa="${UR_RELEASE_KEY_MLDSA:-$script_root/sidecar/RELEASE-KEY.mldsa}"
out="${UR_CHANNELS_OUT:-${BUILD_OUT:-${here:h}/out}/ur-channels/$version}"

[[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || ur_channels_die "$version is not a release version yyyy.m.d-code"
[[ -s "$release/SHA256SUMS" ]] ||
    ur_channels_die "$release holds no SHA256SUMS: only a published release has channels (ur release fetch)"
[[ -s "$release/SHA256SUMS.sig" ]] ||
    ur_channels_die "$release holds no SHA256SUMS.sig: only a signed release has channels"
[[ -s "$release/SHA256SUMS.mldsa" ]] ||
    ur_channels_die "$release holds no SHA256SUMS.mldsa: only a release with both signatures has channels"

# the published keys: one RSA-4096 line and one ML-DSA-87 line, or nothing to verify with until the
# ceremony; an Ed25519 or shorter RSA key, or an ML-DSA-65 one, is an old form and refused (owner decision 822)
[[ -s "$release_key" ]] || ur_channels_die "$release_key does not exist: the release key ceremony (EXT-3) has not run, so no release is signed"
[[ -s "$release_key_mldsa" ]] || ur_channels_die "$release_key_mldsa does not exist: the release key ceremony (EXT-3) has not run, so no release is signed"
key_lines=$(grep -c . "$release_key")
key_type=$(awk 'NF { print $1; exit }' "$release_key")
[[ "$key_lines" == 1 && "$key_type" == ssh-rsa ]] || ur_channels_die "$release_key is not one ssh-rsa key: the release keys are RSA-4096 and ML-DSA-87 (owner decision 822)"
key_bits=$(ssh-keygen -l -f "$release_key" 2> /dev/null | awk '{ print $1 }')
[[ "$key_bits" == 4096 ]] || ur_channels_die "$release_key is not a 4096-bit RSA key"
ur_sign="${UR_SIGN:-ur-sign}"
command -v "$ur_sign" > /dev/null || ur_channels_die "no ur-sign program: build the sidecar repository's cmd/ur-sign and name it in UR_SIGN"
mldsa_fingerprint=$("$ur_sign" fingerprint "$release_key_mldsa") || ur_channels_die "$release_key_mldsa is not one ML-DSA-87 key"
rsa_fingerprint=$(ssh-keygen -l -f "$release_key" | awk '{ print $2 }')

work=$(mktemp -d) || exit 1
staging="$out.rendering.$$"
trap 'rm -rf "$work" "$staging"' EXIT

# the copies verified are the copies read
cp "$release/SHA256SUMS" "$work/SHA256SUMS" && cp "$release/SHA256SUMS.sig" "$work/SHA256SUMS.sig" &&
    cp "$release/SHA256SUMS.mldsa" "$work/SHA256SUMS.mldsa" || exit 1
print -r -- "ur-release namespaces=\"ur-release\" $(awk 'NF { print $1, $2; exit }' "$release_key")" > "$work/allowed_signers"
ssh-keygen -Y verify -f "$work/allowed_signers" -I ur-release -n ur-release -s "$work/SHA256SUMS.sig" < "$work/SHA256SUMS" > "$work/verify.log" 2>&1 || {
    cat "$work/verify.log" >&2
    ur_channels_die "$release/SHA256SUMS.sig does not verify against $release_key"
}
"$ur_sign" verify "$release_key_mldsa" "$work/SHA256SUMS" "$work/SHA256SUMS.mldsa" > "$work/verify.log" 2>&1 || {
    cat "$work/verify.log" >&2
    ur_channels_die "$release/SHA256SUMS.mldsa does not verify against $release_key_mldsa"
}

# the one well-formed line the signed sums hold for a name
ur_channels_sum () {
    local sum
    sum=$(awk -v name="$1" '
        $2 == name { count++; if (NF == 2 && length($1) == 64 && $1 !~ /[^0-9a-f]/) sum = $1 }
        END { if (count == 1 && sum != "") print sum }' "$work/SHA256SUMS")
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
