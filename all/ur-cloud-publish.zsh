#!/usr/bin/env zsh
# Makes a published release's cloud images and its two CloudFormation templates public (DESIGN.md §19.11, D-OPS-25;
# DESIGN-COMPUTE.md D-ENC-22; build/cloud/README.md). run.sh has the images imported privately and puts
# the own cloud's four files in the release's SHA256SUMS; this is the only act that shares them, and only from a release that is
# signed. The owner runs it on a machine signed in to both clouds, right after factury/release's ur-github channel has
# published the release (owner decision 1149): until it has run, nobody can start the new release's images.
#
#   ur release fetch <release-directory> ur-cloud-images.json ur-cloud-aws-<version>.json \
#       ur-cloud-aws-device-<version>.json enclave-measurements.json
#   ur-cloud-publish.zsh <version> <release-directory>
#
# In this order:
#
#   1. ur checks both of the release's signatures again, and the four files against the signed sums
#      (ur-verified-release.zsh).
#   2. build/cloud's scripts check every GCP image, every AMI with its region's block public access, and the templates'
#      S3 keys. They change nothing.
#   3. Only then do they share the images and upload the templates.
#
# A refusal in 1 or 2 changes nothing in either cloud. Every act of 3 can be repeated, so after a failure there, run it
# again. A release that lists not all four is refused: enclave-measurements.json is not published here,
# but without it no device would take a sealed computer at Google.
#
# UR names the ur program (default: ur on PATH). UR_GCLOUD, UR_AWS and UR_CLOUD_MANIFEST pass through to build/cloud's
# scripts. Agents cannot reach either cloud; only the owner runs this.
#
# exit: 0 published; 1 refused or failed; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

ur_cloud_publish_die () {
    print -u2 -- "ur-cloud-publish: $*"
    exit 1
}

(( $# == 2 )) || { print -u2 -- "usage: ur-cloud-publish.zsh <version> <release-directory>"; exit 64 }
version="$1"
release="$2"
here="${0:A:h}"
cloud="${here:h}/cloud"
[[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || ur_cloud_publish_die "$version is not a release version yyyy.m.d-code"
source "$here/ur-verified-release.zsh" || exit 1

work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT
manifest="$work/release/ur-cloud-images.json"
template="$work/release/ur-cloud-aws-$version.json"
device_template="$work/release/ur-cloud-aws-device-$version.json"
ur_verified_release "$release" "$work/release" "${manifest:t}" "${template:t}" \
    "${device_template:t}" enclave-measurements.json ||
    ur_cloud_publish_die "no signed release of ur $version with cloud images is in $release; nothing is shared"

zsh "$cloud/gcp-publish.zsh" check "$version" "$manifest" &&
    zsh "$cloud/aws-publish.zsh" check "$version" "$manifest" &&
    zsh "$cloud/aws-template-upload.zsh" --check "$version" "$manifest" "$template" "$device_template" ||
    ur_cloud_publish_die "the release's cloud images or templates cannot be published; nothing is shared"
zsh "$cloud/gcp-publish.zsh" share "$version" "$manifest" &&
    zsh "$cloud/aws-publish.zsh" share "$version" "$manifest" &&
    zsh "$cloud/aws-template-upload.zsh" "$version" "$manifest" "$template" "$device_template" ||
    ur_cloud_publish_die "publishing the cloud images or the templates failed part way; run this again to finish"
print -r -- "ur $version's cloud images and templates are public"
