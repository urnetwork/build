#!/usr/bin/env zsh
# The signing ceremony's helper (DESIGN.md §4.10, §2.6, D-REPO-12; REPO-M3-01; owner decisions 821's
# answer 6 and 822): ur's releases are promoted, not each signed. When both holders of the two offline
# two-person release keys, one RSA-4096 and one ML-DSA-87, pick a release, they sign its SHA256SUMS
# with this, on the offline machine, twice, and ur-promote.zsh publishes both signatures.
#
#   ur-sign-release.zsh rotate <n> <old-rsa> <old-mldsa> <new-rsa> <new-mldsa> <directory>
#       offline, write release-keys-<n>.json beside the release. All four signatures are required.
#   ur-sign-release.zsh fetch <version> <directory>
#       on a holder's online machine: the release's SHA256SUMS and ur-release.json from its GitHub
#       release, into <directory>, to carry to the offline machine
#   ur-sign-release.zsh sign <version> <rsa-key> <mldsa-key> <directory>
#       on the offline machine: checks that ur-release.json names <version> and is the file the sums
#       list, prints the sums and their own SHA-256 for both holders to compare with what each fetched,
#       asks for the version to be typed back, signs with ssh-keygen -Y sign under namespace ur-release
#       by the RSA-4096 key and with ur-sign under FIPS 204 context ur-release by the ML-DSA-87 key,
#       verifies each signature against its key's public half, and only when both verify writes
#       SHA256SUMS.sig and SHA256SUMS.mldsa beside the sums
#
# UR_SIGN names the ur-sign program, built from the sidecar repository's cmd/ur-sign, which links only
# Go's standard library (default: ur-sign on PATH). UR_RELEASE_KEY and UR_RELEASE_KEY_MLDSA, when set,
# name the published RELEASE-KEY.pub and RELEASE-KEY.mldsa, and each signing key must be its private
# half. No private key touches the build host, the repository or vault: the keys are the offline
# machine's, and nothing here copies them. Namespace, context and identity are all ur-release
# (plan-REPO-small-readings #10). An Ed25519 or shorter RSA key, or an ML-DSA-65 one, is refused.
#
# exit: 0 done; 1 refused; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

ur_sign_die () {
    print -u2 -- "ur-sign-release: $*"
    exit 1
}

ur_sign_usage () {
    print -u2 -- "usage: ur-sign-release.zsh fetch <version> <directory> | sign <version> <rsa-key> <mldsa-key> <directory>"
    exit 64
}

(( $# >= 1 )) || ur_sign_usage
if [[ "$1" == rotate ]]; then
    (( $# == 7 )) || ur_sign_usage
    exec python3 "${0:A:h}/ur/statement.py" "$@"
fi
command="$1"
shift
version="${1:-}"
[[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || ur_sign_die "$version is not a release version yyyy.m.d-code"

case "$command" in
    fetch)
        (( $# == 2 )) || ur_sign_usage
        directory="$2"
        mkdir -p "$directory" || exit 1
        for name in SHA256SUMS ur-release.json uninstall.sh uninstall.ps1; do
            curl -s -S -L --fail-with-body -o "$directory/$name" \
                "https://github.com/urnetwork/build/releases/download/v$version/$name" ||
                ur_sign_die "cannot fetch $name of v$version"
        done
        print -r -- "fetched v$version's sums, release statement and uninstall scripts into $directory"
        print -r -- "SHA-256 of SHA256SUMS: $(shasum -a 256 "$directory/SHA256SUMS" | awk '{ print $1 }')"
        exit 0
        ;;
    sign)
        (( $# == 4 )) || ur_sign_usage
        key="$2"
        mldsa_key="$3"
        directory="$4"
        ;;
    *)
        ur_sign_usage
        ;;
esac

sums="$directory/SHA256SUMS"
release="$directory/ur-release.json"
[[ -s "$sums" && -s "$release" ]] || ur_sign_die "$directory holds no SHA256SUMS and ur-release.json"
[[ -r "$key" ]] || ur_sign_die "cannot read the key $key"
[[ -r "$mldsa_key" ]] || ur_sign_die "cannot read the key $mldsa_key"
for name in SHA256SUMS.sig SHA256SUMS.mldsa; do
    [[ ! -e "$directory/$name" ]] || ur_sign_die "$directory/$name exists already"
done
ur_sign="${UR_SIGN:-ur-sign}"
command -v "$ur_sign" > /dev/null || ur_sign_die "no ur-sign program: build the sidecar repository's cmd/ur-sign and name it in UR_SIGN"

# ur-release.json names this version, and is the very file the sums list
grep -qxF "  \"version\": \"$version\"," "$release" || ur_sign_die "ur-release.json does not name $version"
listed=$(awk '$2 == "ur-release.json" { print $1 }' "$sums")
[[ -n "$listed" && "$listed" == "$(shasum -a 256 "$release" | awk '{ print $1 }')" ]] ||
    ur_sign_die "SHA256SUMS does not list this ur-release.json"
awk 'NF != 2 || length($1) != 64 || $2 !~ /^[A-Za-z0-9][A-Za-z0-9._+-]*$/ { bad = 1 } END { exit bad }' "$sums" ||
    ur_sign_die "SHA256SUMS holds a line that is not shasum -a 256's"
# The public scripts are independent downloads. Bind the actual bytes to this release.
for name in uninstall.sh uninstall.ps1; do
    script="$directory/$name"
    listed=$(awk -v name="$name" '$2 == name { print $1 }' "$sums")
    [[ -s "$script" && ! -L "$script" && "$listed" == "$(shasum -a 256 "$script" | awk '{ print $1 }')" ]] ||
        ur_sign_die "SHA256SUMS does not list this $name"
done

work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT

# the RSA key: 4096 bits, its public half derived from the private one
public_key="$work/rsa.pub"
ssh-keygen -y -f "$key" > "$public_key" 2> /dev/null || ur_sign_die "cannot read the public half of $key"
[[ "$(awk '{ print $1 }' "$public_key")" == ssh-rsa ]] ||
    ur_sign_die "$key is not an RSA key: the release keys are RSA-4096 and ML-DSA-87 (owner decision 822)"
[[ "$(ssh-keygen -l -f "$public_key" | awk '{ print $1 }')" == 4096 ]] ||
    ur_sign_die "$key is not 4096 bits: the release keys are RSA-4096 and ML-DSA-87 (owner decision 822)"
if [[ -n "${UR_RELEASE_KEY:-}" ]]; then
    [[ "$(awk '{ print $1, $2 }' "$public_key")" == "$(awk '{ print $1, $2 }' "$UR_RELEASE_KEY")" ]] ||
        ur_sign_die "$key is not the private half of $UR_RELEASE_KEY"
fi

# the ML-DSA-87 key, which ur-sign parses and refuses in any other form
mldsa_public="$work/mldsa.pub"
"$ur_sign" public "$mldsa_key" > "$mldsa_public" || ur_sign_die "$mldsa_key is not an ML-DSA-87 release key"
if [[ -n "${UR_RELEASE_KEY_MLDSA:-}" ]]; then
    [[ "$(awk '{ print $1, $2 }' "$mldsa_public")" == "$(awk '{ print $1, $2 }' "$UR_RELEASE_KEY_MLDSA")" ]] ||
        ur_sign_die "$mldsa_key is not the private half of $UR_RELEASE_KEY_MLDSA"
fi

print -r -- "Release v$version. Both holders compare these sums with what each fetched:"
print -r -- ""
cat "$sums"
print -r -- ""
print -r -- "SHA-256 of SHA256SUMS: $(shasum -a 256 "$sums" | awk '{ print $1 }')"
print -n -- "Type the version both holders compared, to sign it: "
read -r typed || typed=""
[[ "$typed" == "$version" ]] || ur_sign_die "the holders typed $typed, not $version; nothing is signed"

# The holders checked the original sums. Rebind only ur-release.json, dating the
# release here on the offline machine, never on the build or publication host.
zsh "${0:A:h}/ur-promote.zsh" --prepare "$directory" "$work" || ur_sign_die "cannot prepare the release statement"
ssh-keygen -Y sign -f "$key" -n ur-release "$work/SHA256SUMS" || ur_sign_die "ssh-keygen -Y sign failed"
print -r -- "ur-release namespaces=\"ur-release\" $(awk '{ print $1, $2 }' "$public_key")" > "$work/allowed_signers"
ssh-keygen -Y verify -f "$work/allowed_signers" -I ur-release -n ur-release -s "$work/SHA256SUMS.sig" < "$work/SHA256SUMS" ||
    ur_sign_die "the RSA signature does not verify against the key's own public half; nothing is written"
"$ur_sign" sign "$mldsa_key" "$work/SHA256SUMS" "$work/SHA256SUMS.mldsa" ||
    ur_sign_die "ur-sign sign failed; nothing is written"
"$ur_sign" verify "$mldsa_public" "$work/SHA256SUMS" "$work/SHA256SUMS.mldsa" ||
    ur_sign_die "the ML-DSA-87 signature does not verify against the key's own public half; nothing is written"
cp "$work/SHA256SUMS" "$directory/SHA256SUMS" &&
    cp "$work/ur-release.json" "$directory/ur-release.json" &&
    cp "$work/SHA256SUMS.sig" "$directory/SHA256SUMS.sig" && cp "$work/SHA256SUMS.mldsa" "$directory/SHA256SUMS.mldsa" || {
    rm -f "$directory/SHA256SUMS.sig" "$directory/SHA256SUMS.mldsa"
    ur_sign_die "cannot write the signatures; nothing is written"
}
print -r -- "signed: $directory/SHA256SUMS.sig and $directory/SHA256SUMS.mldsa. Carry the new statement, sums and both signatures back and run ur-promote.zsh $version <sig>."
