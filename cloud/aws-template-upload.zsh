#!/usr/bin/env zsh
# Uploads a signed release's CloudFormation template to URnetwork's public S3 bucket (DESIGN.md §19.11's
# template, D-OPS-25; STORAGE-814's T72). A quick-create link's templateURL must be an S3 URL, so the bucket
# holds one object per release, never overwritten, and its SHA-256 is in the release's signed sums.
#
#   aws-template-upload.zsh [--check] <version> <ur-cloud-images.json> <template>
#
# all/ur-cloud-publish.zsh runs it once both release signatures verify. The template must be the file the signed
# manifest's digest names, which is sidecar's cloud_aws_stack.json at the release commit, the file the apps
# embed (cloud-aws). The object's bucket, region and key come from the signed manifest alone. If an object
# already holds that key, its S3 SHA-256 checksum must be the template's: then the upload was done before
# and nothing changes. Otherwise it is a refusal. The upload sends If-None-Match: * and the template's
# SHA-256, so S3 neither replaces an object written meanwhile nor stores other bytes. The bucket's public
# read policy is the owner's (§23.7). With --check it does the checks alone and uploads nothing, so
# ur-cloud-publish.zsh can check every cloud before it changes any.
#
# UR_AWS names the AWS CLI v2 (default: aws on PATH). UR_CLOUD_MANIFEST names a built manifest tool
# (default: go run of manifest/ beside this script). Agents cannot reach AWS; only the owner runs this.
#
# exit: 0 uploaded or already there; 1 refused or failed; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

template_upload_die () {
    print -u2 -- "aws-template-upload: $*"
    exit 1
}

check_only=0
if [[ "${1:-}" == --check ]]; then
    check_only=1
    shift
fi
(( $# == 3 )) || { print -u2 -- "usage: aws-template-upload.zsh [--check] <version> <ur-cloud-images.json> <template>"; exit 64 }
version="$1"
manifest="${2:A}"
template="${3:A}"
script_dir="${0:A:h}"
aws="${UR_AWS:-aws}"

cloud_manifest () {
    if [[ -n "${UR_CLOUD_MANIFEST:-}" ]]; then
        "$UR_CLOUD_MANIFEST" "$@"
    else
        (cd "$script_dir/manifest" && GOWORK=off GOFLAGS= go run . "$@")
    fi
}

cloud_manifest check -version "$version" -template "$template" "$manifest" ||
    template_upload_die "$template is not the template release $version's signed manifest names"
row=$(cloud_manifest rows -version "$version" "$manifest" template) || template_upload_die "cannot read $manifest's template"
fields=("${(@ps:\t:)row}")
(( ${#fields} == 6 )) || template_upload_die "the manifest tool printed \"$row\""
digest="${fields[2]}" bucket="${fields[3]}" region="${fields[4]}" key="${fields[5]}" url="${fields[6]}"
checksum=$(python3 -I -c 'import base64, sys; print(base64.b64encode(bytes.fromhex(sys.argv[1])).decode())' "$digest") ||
    template_upload_die "cannot encode $digest"

work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT

# The object's SHA-256 checksum, "absent" when no object holds the key, or a failure.
stored_checksum () {
    local stored
    if stored=$("$aws" s3api head-object --region "$region" --bucket "$bucket" --key "$key" --checksum-mode ENABLED \
        --query ChecksumSHA256 --output text 2> "$work/head.err"); then
        print -r -- "$stored"
    elif grep -qE '\(404\)|Not Found' "$work/head.err"; then
        print -r -- absent
    else
        cat "$work/head.err" >&2
        return 1
    fi
}

stored=$(stored_checksum) || template_upload_die "cannot read s3://$bucket/$key"
if [[ "$stored" != absent && "$stored" != "$checksum" ]]; then
    template_upload_die "s3://$bucket/$key already holds other bytes; a release's template is never overwritten"
fi
(( check_only )) && exit 0
if [[ "$stored" == absent ]]; then
    if ! "$aws" s3api put-object --region "$region" --bucket "$bucket" --key "$key" --body "$template" \
        --content-type application/json --checksum-algorithm SHA256 --checksum-sha256 "$checksum" \
        --if-none-match '*' > /dev/null; then
        # Another upload may have won; only the same bytes count as done.
        stored=$(stored_checksum) || template_upload_die "cannot read s3://$bucket/$key"
        [[ "$stored" == "$checksum" ]] || template_upload_die "cannot upload $template to s3://$bucket/$key"
    fi
fi
print -r -- "template $url"
