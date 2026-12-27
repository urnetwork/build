#!/usr/bin/env zsh
# Publishes a release's GCP images (DESIGN.md §19.11's cloud images, D-OPS-25; DESIGN-COMPUTE.md D-ENC-22;
# STORAGE-814's T72) in two acts, so nothing is public before its release is signed:
#
#   gcp-publish.zsh import <role> <version> <raw disk>
#   gcp-publish.zsh share <version> <ur-cloud-images.json>
#   gcp-publish.zsh check <version> <ur-cloud-images.json>
#
# import runs in the release pipeline after the image's two builds have matched. It packs the raw disk as
# GCP's disk.raw tarball and uploads it to the staging bucket under its own digest. It then creates the image
# ur-<role>-<version with dots as hyphens> in the publishing project, in family ur-<role>, with the guest OS
# features its role needs, and with its raw disk's SHA-256 in the description. It grants no access to anyone
# else. It prints one row for manifest write's -gcp: role, digest, project, name, family and features. An
# image of that name that already exists is reused only if its description names the same digest. Any other
# existing image is a refusal: an image is never overwritten.
#
# The enclave image is imported with Secure Boot's list of allowed files, which gcpmeasure makes from the raw disk: the
# digest of its one boot file and nothing else, in place of Google's own list. sidecar starts it with Secure Boot on, so
# its machines start that file alone. An image without exactly such a list is refused at import, check and share: with
# Google's list our boot file would not start, and with a longer one another file would.
#
# share runs from all/ur-cloud-publish.zsh once both release signatures verify. For each GCP image the
# signed manifest names, it first checks that the image's description holds the manifest's digest, for all of
# them, and only then grants roles/compute.imageUser to allAuthenticatedUsers. That is the widest grant an
# image takes; a shared image is found by its exact name. check does share's checks and changes nothing, so
# ur-cloud-publish.zsh can check every cloud before it changes any.
#
# UR_CLOUD_GCP_PROJECT names the publishing project and UR_CLOUD_GCP_STAGING_BUCKET the staging bucket, both
# the owner's (§23.7). UR_GCLOUD names gcloud (default: gcloud on PATH). UR_TAR names GNU tar (default: tar
# on PATH, which is GNU tar on the Linux builder). UR_CLOUD_MANIFEST names a built manifest tool and
# UR_CLOUD_GCPMEASURE a built gcpmeasure (default: go run of manifest/ and gcpmeasure/ beside this script). Agents
# cannot reach either cloud; only the owner runs this.
#
# exit: 0 done; 1 refused or failed; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

gcp_publish_die () {
    print -u2 -- "gcp-publish: $*"
    exit 1
}

gcp_publish_usage () {
    print -u2 -- "usage: gcp-publish.zsh import <enclave|indexer> <version> <raw disk>"
    print -u2 -- "       gcp-publish.zsh share|check <version> <ur-cloud-images.json>"
    exit 64
}

script_dir="${0:A:h}"
gcloud="${UR_GCLOUD:-gcloud}"
tar_program="${UR_TAR:-tar}"

sha256_of () {
    if command -v sha256sum > /dev/null; then
        sha256sum -- "$1" | awk '{ print $1 }'
    else
        shasum -a 256 -- "$1" | awk '{ print $1 }'
    fi
}

cloud_manifest () {
    if [[ -n "${UR_CLOUD_MANIFEST:-}" ]]; then
        "$UR_CLOUD_MANIFEST" "$@"
    else
        (cd "$script_dir/manifest" && GOWORK=off GOFLAGS= go run . "$@")
    fi
}

gcpmeasure () {
    if [[ -n "${UR_CLOUD_GCPMEASURE:-}" ]]; then
        "$UR_CLOUD_GCPMEASURE" "$@"
    else
        (cd "$script_dir/gcpmeasure" && GOWORK=off GOFLAGS= go run . "$@")
    fi
}

# Secure Boot's list of allowed files of an image in the publishing project, as Google gives it: base64.
image_boot_list () {
    "$gcloud" compute images describe "$2" --project "$1" --format 'value(shieldedInstanceInitialState.dbs[].content)'
}

# The start of an EFI_SIGNATURE_LIST of 76 bytes with one SHA-256, in base64: its type, its length, no header, one
# entry's length. 104 characters are the whole list.
boot_list_start="JhbEwUxQkkCsqUH5NpNDKEwAAAAAAAAAMAAA"

# The guest OS features of a role's image (DESIGN.md §19.11), in the manifest's order.
gcp_features () {
    case "$1" in
        enclave) print -r -- "GVNIC,SEV_SNP_CAPABLE,TDX_CAPABLE,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE" ;;
        indexer) print -r -- "GVNIC,UEFI_COMPATIBLE,VIRTIO_SCSI_MULTIQUEUE" ;;
    esac
}

(( $# >= 1 )) || gcp_publish_usage
case "$1" in
import)
    (( $# == 4 )) || gcp_publish_usage
    role="$2"
    version="$3"
    raw="${4:A}"
    [[ "$role" == enclave || "$role" == indexer ]] || gcp_publish_usage
    [[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || gcp_publish_die "$version is not a release version yyyy.m.d-code"
    [[ -f "$raw" && -s "$raw" ]] || gcp_publish_die "$raw is not a raw disk"
    project="${UR_CLOUD_GCP_PROJECT:-}"
    bucket="${UR_CLOUD_GCP_STAGING_BUCKET:-}"
    [[ -n "$project" && -n "$bucket" ]] || gcp_publish_die "UR_CLOUD_GCP_PROJECT and UR_CLOUD_GCP_STAGING_BUCKET must name the publishing project and its staging bucket"
    digest=$(sha256_of "$raw")
    name="ur-$role-${version//./-}"
    family="ur-$role"
    features=$(gcp_features "$role")
    description="ur $role $version sha256:$digest"
    work=$(mktemp -d) || exit 1
    trap 'rm -rf "$work"' EXIT
    boot_list=()
    if [[ "$role" == enclave ]]; then
        gcpmeasure db "$raw" "$work/db.esl" || gcp_publish_die "cannot read $raw's boot file"
        boot_list_base64=$(base64 < "$work/db.esl" | tr -d '\n')
        boot_list=(--signature-database-file "$work/db.esl")
    fi

    existing=$("$gcloud" compute images list --project "$project" --filter "name=$name" --format 'value(description)') ||
        gcp_publish_die "cannot list $project's images"
    if [[ -n "$existing" ]]; then
        [[ "$existing" == "$description" ]] ||
            gcp_publish_die "$project already holds an image $name of other bytes; an image is never overwritten"
        print -u2 -- "gcp-publish: $name already holds sha256:$digest"
    else
        # GCP imports a gzip tarball holding disk.raw alone. Its object is named by its own digest, so an
        # upload that a failure interrupted is resumed rather than mixed with other bytes.
        ln -s "$raw" "$work/disk.raw" || exit 1
        "$tar_program" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --format=oldgnu -S -h -c -f - -C "$work" disk.raw |
            gzip -n > "$work/image.tar.gz" || gcp_publish_die "cannot pack $raw"
        tarball_digest=$(sha256_of "$work/image.tar.gz")
        object="gs://$bucket/ur/$version/$tarball_digest.tar.gz"
        "$gcloud" storage cp --no-clobber "$work/image.tar.gz" "$object" || gcp_publish_die "cannot upload $object"
        "$gcloud" compute images create "$name" --project "$project" --source-uri "$object" --family "$family" \
            --guest-os-features "$features" --architecture X86_64 --description "$description" "${boot_list[@]}" ||
            gcp_publish_die "cannot create $name"
    fi
    if [[ "$role" == enclave ]]; then
        stored_boot_list=$(image_boot_list "$project" "$name") || gcp_publish_die "cannot read $name's Secure Boot list"
        [[ "$stored_boot_list" == "$boot_list_base64" ]] ||
            gcp_publish_die "$name does not allow exactly this image's boot file; delete the image and import it again"
    fi
    print -r -- "$role"$'\t'"$digest"$'\t'"$project"$'\t'"$name"$'\t'"$family"$'\t'"$features"
    ;;
share|check)
    (( $# == 3 )) || gcp_publish_usage
    version="$2"
    manifest="${3:A}"
    rows=$(cloud_manifest rows -version "$version" "$manifest" gcp) || gcp_publish_die "$manifest is not release $version's cloud image manifest"
    [[ -n "$rows" ]] || gcp_publish_die "$manifest names no GCP image"
    # Every image is checked before any is shared, so a refusal shares nothing.
    for row in "${(@f)rows}"; do
        fields=("${(@ps:\t:)row}")
        (( ${#fields} == 4 )) || gcp_publish_die "the manifest tool printed \"$row\""
        role="${fields[1]}" digest="${fields[2]}" project="${fields[3]}" name="${fields[4]}"
        description=$("$gcloud" compute images describe "$name" --project "$project" --format 'value(description)') ||
            gcp_publish_die "$project has no image $name"
        [[ "$description" == "ur $role $version sha256:$digest" ]] ||
            gcp_publish_die "$name in $project is not the image the signed manifest names"
        if [[ "$role" == enclave ]]; then
            stored_boot_list=$(image_boot_list "$project" "$name") || gcp_publish_die "cannot read $name's Secure Boot list"
            [[ "$stored_boot_list" == "$boot_list_start"* ]] && (( ${#stored_boot_list} == 104 )) ||
                gcp_publish_die "$name does not allow exactly one boot file, so its machines would not start or would start another one"
        fi
    done
    [[ "$1" == check ]] && exit 0
    for row in "${(@f)rows}"; do
        fields=("${(@ps:\t:)row}")
        "$gcloud" compute images add-iam-policy-binding "${fields[4]}" --project "${fields[3]}" \
            --member allAuthenticatedUsers --role roles/compute.imageUser > /dev/null ||
            gcp_publish_die "cannot share ${fields[4]}"
        print -r -- "shared ${fields[4]} from ${fields[3]}"
    done
    ;;
*)
    gcp_publish_usage
    ;;
esac
