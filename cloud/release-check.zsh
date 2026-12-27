#!/usr/bin/env zsh
# What a release's own cloud must have before it is one (build/cloud/README.md). run.sh runs both checks; either refuses
# the release, since its apps would show a cloud that they can't make a computer in.
#
#   release-check.zsh source <sidecar checkout>
#       before hours of building: cloud_release_values.json has every value, and AWS's prices are at most 35 days old
#   release-check.zsh images <version> <sidecar commit> <sidecar checkout> <folder>
#       before the sums: folder holds the release's four files, each of this version and commit, and the values name the
#       project and the bucket that these images and templates are in. Prints the four names, one on a line:
#       ur-cloud-images.json, ur-cloud-aws-<version>.json (a new stack), ur-cloud-aws-device-<version>.json (another
#       device of the person's for a stack) and enclave-measurements.json (what the enclave image measures to at Google)
#
# UR_CLOUD_MANIFEST, UR_CLOUD_GCPMEASURE and UR_CLOUD_AWSPRICES name built tools (default: go run of manifest/,
# gcpmeasure/ and awsprices/ beside this script). It reads files alone and reaches no cloud.
#
# exit: 0 in order; 1 refused; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

# The oldest prices a release may show, in days.
max_price_age_days=35

release_check_die () {
    print -u2 -- "release-check: $*"
    exit 1
}

script_dir="${0:A:h}"

# Runs the tool of this folder's name, or the built one that the variable names.
cloud_tool () {
    local built="$1" name="$2"
    shift 2
    if [[ -n "$built" ]]; then
        "$built" "$@"
    else
        (cd "$script_dir/$name" && GOWORK=off GOFLAGS= go run . "$@")
    fi
}
cloud_manifest () { cloud_tool "${UR_CLOUD_MANIFEST:-}" manifest "$@" }
gcpmeasure () { cloud_tool "${UR_CLOUD_GCPMEASURE:-}" gcpmeasure "$@" }
awsprices () { cloud_tool "${UR_CLOUD_AWSPRICES:-}" awsprices "$@" }

case "${1:-} $#" in
"source 2")
    sidecar="${2:A}"
    cloud_manifest values "$sidecar/cloud_release_values.json" ||
        release_check_die "fill sidecar's cloud_release_values.json (OWNER-STEPS N3); without it this is a test version"
    awsprices check -max-age-days $max_price_age_days "$sidecar/cloud_aws_prices.json" ||
        release_check_die "write AWS's prices new and commit them to sidecar"
    ;;
"images 5")
    version="$2" commit="$3" sidecar="${4:A}" folder="${5:A}"
    manifest="$folder/ur-cloud-images.json" template="$folder/ur-cloud-aws-$version.json"
    device_template="$folder/ur-cloud-aws-device-$version.json" measurements="$folder/enclave-measurements.json"
    for file in "$manifest" "$template" "$device_template" "$measurements"; do
        [[ -s "$file" ]] || release_check_die "$folder has no ${file:t}; run the image pipeline from sidecar $commit (build/cloud/README.md), then resume"
    done
    cloud_manifest check -version "$version" -sidecar-commit "$commit" -template "$template" \
        -template-source "$sidecar/cloud_aws_stack.json" "$manifest" ||
        release_check_die "the images or the template are not of this release"
    cmp -s "$device_template" "$sidecar/cloud_aws_device.json" ||
        release_check_die "${device_template:t} is not cloud_aws_device.json of sidecar $commit"
    cloud_manifest values -version "$version" -manifest "$manifest" "$sidecar/cloud_release_values.json" ||
        release_check_die "the apps would look for the images or the template somewhere else"
    rows=$(cloud_manifest rows -version "$version" "$manifest" gcp) || release_check_die "cannot read $manifest"
    enclave=""
    for row in "${(@f)rows}"; do
        fields=("${(@ps:\t:)row}")
        [[ "${fields[1]}" == enclave ]] && enclave="${fields[2]}"
    done
    [[ -n "$enclave" ]] || release_check_die "$manifest names no enclave image at Google"
    gcpmeasure check -version "$version" -sidecar-commit "$commit" -image-sha256 "$enclave" \
        -shapes "$script_dir/gcp-enclave-shapes.txt" "$measurements" ||
        release_check_die "enclave-measurements.json is not of this release's image, so no device would take a sealed computer at Google"
    print -rl -- "${manifest:t}" "${template:t}" "${device_template:t}" "${measurements:t}"
    ;;
*)
    print -u2 -- "usage: release-check.zsh source <sidecar checkout>"
    print -u2 -- "       release-check.zsh images <version> <sidecar commit> <sidecar checkout> <folder>"
    exit 64
    ;;
esac
