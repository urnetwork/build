#!/usr/bin/env zsh
# Promotes a signed ur release to ur.io (DESIGN.md §4.10, D-REPO-12; REPO-M3-01; owner decisions 821's
# answer 6 and 822): once both holders have signed a release's SHA256SUMS twice (ur-sign-release.zsh),
# this verifies both signatures again, the RSA-4096 one against the published RELEASE-KEY.pub with
# ssh-keygen and the ML-DSA-87 one against RELEASE-KEY.mldsa with ur-sign, then stages
#
#   mmm/ur.io/astro/public/app/ur/<version>/SHA256SUMS
#   mmm/ur.io/astro/public/app/ur/<version>/SHA256SUMS.sig
#   mmm/ur.io/astro/public/app/ur/<version>/SHA256SUMS.mldsa
#   mmm/ur.io/astro/public/app/ur/latest.json, a copy of the release's ur-release.json
#   mmm/ur.io/astro/public/app/ur/<version>/ur-cloud-images.json, when the signed sums list it
#
# as one commit on the mmm checkout for the owner to push and deploy. A release whose sums list
# ur-cloud-images.json also has its cloud images made public and its CloudFormation template uploaded
# here, only after both signatures verify (DESIGN.md §19.11, D-OPS-25; build/cloud/README.md). ur.io
# serves that tree at https://ur.io/app/ur/, ahead of the web app's routes (owner decision 820).
# install.sh reads latest.json, verifies the sums' RSA signature and latest.json's own line in them, then
# fetches the artifact from the GitHub release. ur's artifacts are not copied here: GitHub serves them, and
# the signed sums bind them.
#
# Owner decision 1149 moved the release: factury/release's ur-github channel publishes it, signed, on
# github.com/urnetwork/sidecar/releases, where ur update, install.sh and ur.io's build read it, and nothing
# reads this tree's sums any more. This stays for the two holders' keys while the owner has not chosen which
# keys sign: it prepares the statement they sign, makes the cloud images public and publishes the two keys.
#
#   ur-promote.zsh --refresh <new-directory>
#       after 30 days, stage the newest release for both holders to sign and promote again
#   ur-promote.zsh --prepare <release-directory> <work-directory>
#       offline only, called by ur-sign-release to bind signed, expires and sizes before signing
#   ur-promote.zsh <version> <sig>
#       on a key change, the new pair signs the sums and release-keys-<n>.json must sit beside them
#
# <sig> is SHA256SUMS.sig, with the release's SHA256SUMS, SHA256SUMS.mldsa and ur-release.json beside
# it. UR_RELEASE_KEY and UR_RELEASE_KEY_MLDSA name the published keys (default: the sidecar checkout's
# RELEASE-KEY.pub and RELEASE-KEY.mldsa beside this build checkout), UR_SIGN the ur-sign program
# (default: ur-sign on PATH), and UR_PROMOTE_MMM the mmm checkout (default: beside it too).
#
# It refuses a release without both signatures, either signature that does not verify, a key in an old
# form (Ed25519, RSA under 4096 bits, ML-DSA-65), sums that do not list this ur-release.json, an
# ur-release.json of another version, a latest.json it would move backward and a dirty mmm, and a
# refusal changes nothing. Neither key file exists until the key ceremony (EXT-3), and the absence of
# either is a refusal: never commit a placeholder. Publishing waits on D-TRUST-3: no sidecar ships
# before stage 1 and 7-day tokens. Nothing here pushes.
#
# exit: 0 promoted; 1 refused; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

ur_promote_die () {
    print -u2 -- "ur-promote: $*"
    exit 1
}

statement="${0:A:h}/ur/statement.py"
if [[ "${1:-}" == --prepare && $# == 3 ]]; then
    exec python3 "$statement" prepare "$2" "$3"
fi
(( $# == 2 )) || { print -u2 -- "usage: ur-promote.zsh <version> <SHA256SUMS.sig>"; exit 64 }
version="$1"
signature="$2"
script_root="${0:A:h:h:h}"
release_key="${UR_RELEASE_KEY:-$script_root/sidecar/RELEASE-KEY.pub}"
release_key_mldsa="${UR_RELEASE_KEY_MLDSA:-$script_root/sidecar/RELEASE-KEY.mldsa}"
mmm="${UR_PROMOTE_MMM:-$script_root/mmm}"
public="ur.io/astro/public/app/ur"
refresh=""
if [[ "$version" == --refresh ]]; then
    refresh="$2"
    version=$(sed -n 's/^  "version": "\([0-9.]*-[0-9]*\)",$/\1/p' "$mmm/$public/latest.json")
    signature="$mmm/$public/$version/SHA256SUMS.sig"
fi

[[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || ur_promote_die "$version is not a release version yyyy.m.d-code"
directory="${signature:h}"
sums="$directory/SHA256SUMS"
mldsa_signature="$directory/SHA256SUMS.mldsa"
release="$directory/ur-release.json"
[[ -z "$refresh" ]] || release="$mmm/$public/latest.json"
[[ -s "$signature" && -s "$mldsa_signature" && -s "$sums" && -s "$release" ]] ||
    ur_promote_die "$directory must hold SHA256SUMS, both its signatures SHA256SUMS.sig and SHA256SUMS.mldsa, and ur-release.json"

# the published keys: one RSA-4096 line and one ML-DSA-87 line, or nothing to verify with until the
# ceremony; an Ed25519 or shorter RSA key, or an ML-DSA-65 one, is an old form and refused (owner decision 822)
[[ -s "$release_key" ]] || ur_promote_die "$release_key does not exist: the release key ceremony (EXT-3) has not run, so no release is signed"
[[ -s "$release_key_mldsa" ]] || ur_promote_die "$release_key_mldsa does not exist: the release key ceremony (EXT-3) has not run, so no release is signed"
key_lines=$(grep -c . "$release_key")
key_type=$(awk 'NF { print $1; exit }' "$release_key")
[[ "$key_lines" == 1 && "$key_type" == ssh-rsa ]] || ur_promote_die "$release_key is not one ssh-rsa key: the release keys are RSA-4096 and ML-DSA-87 (owner decision 822)"
key_bits=$(ssh-keygen -l -f "$release_key" 2> /dev/null | awk '{ print $1 }')
[[ "$key_bits" == 4096 ]] || ur_promote_die "$release_key is not a 4096-bit RSA key"
ur_sign="${UR_SIGN:-ur-sign}"
command -v "$ur_sign" > /dev/null || ur_promote_die "no ur-sign program: build the sidecar repository's cmd/ur-sign and name it in UR_SIGN"
mldsa_fingerprint=$("$ur_sign" fingerprint "$release_key_mldsa") || ur_promote_die "$release_key_mldsa is not one ML-DSA-87 key"
rsa_fingerprint=$(ssh-keygen -l -f "$release_key" | awk '{ print $2 }')

work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT
print -r -- "ur-release namespaces=\"ur-release\" $(awk 'NF { print $1, $2; exit }' "$release_key")" > "$work/allowed_signers"
ssh-keygen -Y verify -f "$work/allowed_signers" -I ur-release -n ur-release -s "$signature" < "$sums" > "$work/verify.log" 2>&1 || {
    cat "$work/verify.log" >&2
    ur_promote_die "SHA256SUMS.sig does not verify against $release_key"
}
"$ur_sign" verify "$release_key_mldsa" "$sums" "$mldsa_signature" > "$work/verify.log" 2>&1 || {
    cat "$work/verify.log" >&2
    ur_promote_die "SHA256SUMS.mldsa does not verify against $release_key_mldsa"
}
awk 'NF != 2 || length($1) != 64 || $2 !~ /^[A-Za-z0-9][A-Za-z0-9._+-]*$/ { bad = 1 } END { exit bad }' "$sums" ||
    ur_promote_die "SHA256SUMS holds a line that is not shasum -a 256's"
# The public scripts are independent downloads. Bind the actual bytes to this release.
for name in uninstall.sh uninstall.ps1; do
    script="$mmm/ur.io/astro/public/app/$name"
    listed=$(awk -v name="$name" '$2 == name { print $1 }' "$sums")
    [[ -s "$script" && ! -L "$script" && "$listed" == "$(shasum -a 256 "$script" | awk '{ print $1 }')" ]] ||
        ur_promote_die "SHA256SUMS does not list this $name"
done
listed=$(awk '$2 == "ur-release.json" { print $1 }' "$sums")
[[ -n "$listed" && "$listed" == "$(shasum -a 256 "$release" | awk '{ print $1 }')" ]] ||
    ur_promote_die "the signed SHA256SUMS does not list this ur-release.json"
grep -qxF "  \"version\": \"$version\"," "$release" || ur_promote_die "ur-release.json is not version $version's"

if [[ -n "$refresh" ]]; then
    python3 "$statement" refresh "$mmm/$public" "$refresh"
    exit $?
fi

# An image can serve only a whole key-origin release. Keep the large assets on
# the release; the image builder checks each byte against this signed selection.
python3 - "$release" "$sums" <<'PY' || ur_promote_die "release does not list the complete signed ur browser bundle"
import json, re, sys
from pathlib import Path

artifacts = json.loads(Path(sys.argv[1]).read_bytes())["artifacts"]
signed = [line.split("  ")[1] for line in Path(sys.argv[2]).read_text().splitlines()
          if re.fullmatch(r"[0-9a-f]{64}  [A-Za-z0-9][A-Za-z0-9._+-]*", line)]
for name in ("index.html", "loader.js", "worker.js", "sidecar.wasm"):
    if not isinstance(artifacts, list) or artifacts.count(name) != 1 or signed.count(name) != 1:
        sys.exit(1)
PY

# a release version as numbers: yyyy, m, d and the code, compared in that order
ur_promote_older () {
    local -a a b
    local index
    a=(${(s:.:)${1/-/.}})
    b=(${(s:.:)${2/-/.}})
    for index in 1 2 3 4; do
        (( a[index] < b[index] )) && return 0
        (( a[index] > b[index] )) && return 1
    done
    return 1
}
latest="$mmm/$public/latest.json"
if [[ -e "$latest" ]]; then
    current=$(sed -n 's/^  "version": "\([0-9.]*-[0-9]*\)",$/\1/p' "$latest")
    [[ -n "$current" ]] || ur_promote_die "$latest names no version"
    ur_promote_older "$version" "$current" && ur_promote_die "latest.json is at $current, and $version would move it backward"
fi

python3 "$statement" check "$directory" "$mmm/$public" "$version" ||
    ur_promote_die "invalid release statement or refresh"
rotation=$(python3 "$statement" rotation "$directory" "$mmm/$public" "$release_key" "$release_key_mldsa" "$ur_sign") ||
    ur_promote_die "release key change needs the next statement signed by both pairs"
key_files=("$public/../release-key.pub" "$public/../release-key.mldsa")
if [[ -n "$rotation" ]]; then
    key_files+=("$public/keys/$rotation")
fi
[[ -d "$mmm/.git" || -f "$mmm/.git" ]] || ur_promote_die "$mmm is not a git checkout"
[[ -z "$(git -C "$mmm" status --porcelain --untracked-files=all)" ]] || ur_promote_die "$mmm has changes outside a commit"
head=$(git -C "$mmm" rev-parse HEAD) || exit 1

# Cloud images (DESIGN.md §19.11, D-OPS-25; STORAGE-814's T72). A release whose signed sums list
# ur-cloud-images.json carries the cloud wizard's images and template. run.sh imported the images privately
# and wrote the manifest; promotion is the only act that makes them public. Promotion first checks that both
# files beside the sums are the signed ones. Then build/cloud's scripts check every GCP image, every AMI
# with its region's block public access, and the template's S3 key before any of them changes anything.
# Then the scripts share the images and upload the template. The manifest is staged beside the sums, where
# the apps' cloud_release.go reads it. A cloud failure leaves mmm unchanged. Every act is idempotent, so
# promoting again resumes. UR_CLOUD_MANIFEST passes through to those scripts. A release without the manifest
# publishes no cloud image, and the wizard refuses it.
cloud_manifest="$directory/ur-cloud-images.json"
cloud_template="$directory/ur-cloud-aws-$version.json"
cloud_scripts="${0:A:h:h}/cloud"
listed_manifest=$(awk '$2 == "ur-cloud-images.json" { print $1 }' "$sums")
listed_template=$(awk -v name="${cloud_template:t}" '$2 == name { print $1 }' "$sums")
cloud_files=()
# A signing refresh retains exactly the previous artifact digests and sizes.
# It never reimports, changes the visibility of or uploads cloud resources.
if [[ "$version" != "${current:-}" && ( -n "$listed_manifest" || -n "$listed_template" ) ]]; then
    [[ -n "$listed_manifest" && -n "$listed_template" ]] ||
        ur_promote_die "the signed SHA256SUMS lists one of ur-cloud-images.json and ${cloud_template:t} without the other"
    [[ -s "$cloud_manifest" && "$listed_manifest" == "$(shasum -a 256 "$cloud_manifest" | awk '{ print $1 }')" ]] ||
        ur_promote_die "the signed SHA256SUMS does not list this ur-cloud-images.json"
    [[ -s "$cloud_template" && "$listed_template" == "$(shasum -a 256 "$cloud_template" | awk '{ print $1 }')" ]] ||
        ur_promote_die "the signed SHA256SUMS does not list this ${cloud_template:t}"
    zsh "$cloud_scripts/gcp-publish.zsh" check "$version" "$cloud_manifest" &&
        zsh "$cloud_scripts/aws-publish.zsh" check "$version" "$cloud_manifest" &&
        zsh "$cloud_scripts/aws-template-upload.zsh" --check "$version" "$cloud_manifest" "$cloud_template" ||
        ur_promote_die "the release's cloud images or template cannot be published; nothing is shared and mmm is unchanged"
    zsh "$cloud_scripts/gcp-publish.zsh" share "$version" "$cloud_manifest" &&
        zsh "$cloud_scripts/aws-publish.zsh" share "$version" "$cloud_manifest" &&
        zsh "$cloud_scripts/aws-template-upload.zsh" "$version" "$cloud_manifest" "$cloud_template" ||
        ur_promote_die "publishing the cloud images or template failed; mmm is unchanged, and promoting again resumes"
    cloud_files=("$public/$version/ur-cloud-images.json")
fi

# every check has passed; now the files and one commit, undone if the commit fails
mkdir -p "$mmm/$public/$version" "$mmm/$public/keys" || exit 1
cp "$release_key" "$mmm/$public/../release-key.pub" &&
    cp "$release_key_mldsa" "$mmm/$public/../release-key.mldsa" &&
    { [[ -z "$rotation" ]] || cp "$directory/$rotation" "$mmm/$public/keys/$rotation" } &&
cp "$sums" "$mmm/$public/$version/SHA256SUMS" &&
    cp "$signature" "$mmm/$public/$version/SHA256SUMS.sig" &&
    cp "$mldsa_signature" "$mmm/$public/$version/SHA256SUMS.mldsa" &&
    cp "$release" "$mmm/$public/latest.json" &&
    { (( ${#cloud_files} == 0 )) || cp "$cloud_manifest" "$mmm/$public/$version/ur-cloud-images.json" } &&
    git -C "$mmm" add -- "$public/$version/SHA256SUMS" "$public/$version/SHA256SUMS.sig" "$public/$version/SHA256SUMS.mldsa" "$public/latest.json" "${key_files[@]}" "${cloud_files[@]}" &&
    git -C "$mmm" commit -q -m "Promote ur $version: its signed SHA256SUMS and latest.json on ur.io" || {
        git -C "$mmm" reset -q --hard "$head"
        git -C "$mmm" clean -q -fd -- "$public"
        ur_promote_die "the promotion commit failed; mmm is back at $head"
    }
print -r -- "promoted ur $version in $mmm, signed by RSA-4096 $rsa_fingerprint and ML-DSA-87 $mldsa_fingerprint"
print -r -- "owner: git -C $mmm push origin $(git -C "$mmm" symbolic-ref --quiet --short HEAD || print -r -- HEAD)"
