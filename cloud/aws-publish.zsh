#!/usr/bin/env zsh
# Publishes a release's AWS images (DESIGN.md §19.11's cloud images, D-OPS-25; DESIGN-COMPUTE.md D-ENC-22;
# STORAGE-814's T72) in two acts, so nothing is public before its release is signed:
#
#   aws-publish.zsh import <role> <version> <raw disk> <home region> [<region>...]
#   aws-publish.zsh share <version> <ur-cloud-images.json>
#   aws-publish.zsh check <version> <ur-cloud-images.json>
#
# import runs in the release pipeline after the image's two builds have matched. It uploads the raw disk to
# the staging bucket in the home region, under its own digest. It imports it as an unencrypted snapshot,
# because a public AMI's snapshots must be unencrypted. It registers AMI ur-<role>-<version> in UEFI boot mode
# with ENA and IMDSv2 required, tagged with its raw disk's SHA-256, its release and its role. It copies the
# AMI with its tags into each further region, since an AMI is regional. AWS's enclave AMI goes to its two
# shared-tenancy SEV-SNP regions, US East (Ohio) and Europe (Ireland). The indexer AMI goes to every region the
# wizard offers. Nothing is shared. It prints one row per region for manifest write's -aws: role, digest,
# region, AMI and name. An AMI of that name that already exists in a region is reused only if its ur:sha256
# tag is the same digest. Any other is a refusal: an AMI is never replaced.
#
# share runs from all/ur-cloud-publish.zsh once both release signatures verify. It checks the whole manifest before
# changing anything. Each region it names must have AMI block public access off. Each AMI must carry the
# manifest's digest in its ur:sha256 tag. Only then does it add launchPermission for group all to every AMI.
# AWS deprecates a public AMI two years after its creation. check does share's checks and changes nothing,
# so ur-cloud-publish.zsh can check every cloud before it changes any.
#
# UR_CLOUD_AWS_STAGING_BUCKET names the import bucket in the home region, the owner's (§23.7), with the
# vmimport service role the import needs. UR_CLOUD_AWS_TPM_SUPPORT=v2.0 registers NitroTPM support. It stays
# unset until M8's entry check shows NitroTPM quoting beside SEV-SNP (STORAGE-814 section 10's vendor
# details). UR_AWS names the AWS CLI v2 (default: aws on PATH). UR_CLOUD_MANIFEST names a built manifest tool
# (default: go run of manifest/ beside this script). Agents cannot reach AWS; only the owner runs this.
#
# exit: 0 done; 1 refused or failed; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

aws_publish_die () {
    print -u2 -- "aws-publish: $*"
    exit 1
}

aws_publish_usage () {
    print -u2 -- "usage: aws-publish.zsh import <enclave|indexer> <version> <raw disk> <home region> [<region>...]"
    print -u2 -- "       aws-publish.zsh share|check <version> <ur-cloud-images.json>"
    exit 64
}

script_dir="${0:A:h}"
aws="${UR_AWS:-aws}"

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

# The id and ur:sha256 tag of this account's AMI of a name in a region, or nothing.
aws_existing () {
    "$aws" ec2 describe-images --region "$1" --owners self --filters "Name=name,Values=$2" \
        --query 'Images[].[ImageId, Tags[?Key==`ur:sha256`] | [0].Value]' --output text
}

(( $# >= 1 )) || aws_publish_usage
case "$1" in
import)
    (( $# >= 5 )) || aws_publish_usage
    role="$2"
    version="$3"
    raw="${4:A}"
    regions=("${@[5,-1]}")
    [[ "$role" == enclave || "$role" == indexer ]] || aws_publish_usage
    [[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || aws_publish_die "$version is not a release version yyyy.m.d-code"
    [[ -f "$raw" && -s "$raw" ]] || aws_publish_die "$raw is not a raw disk"
    for region in "${regions[@]}"; do
        [[ "$region" =~ '^[a-z]{2}(-[a-z]+)+-[0-9]$' ]] || aws_publish_die "$region is not an AWS region"
    done
    unique_regions=("${(@u)regions}")
    (( ${#unique_regions} == ${#regions} )) || aws_publish_die "a region is named twice"
    bucket="${UR_CLOUD_AWS_STAGING_BUCKET:-}"
    [[ -n "$bucket" ]] || aws_publish_die "UR_CLOUD_AWS_STAGING_BUCKET must name the import bucket in ${regions[1]}"
    home="${regions[1]}"
    digest=$(sha256_of "$raw")
    name="ur-$role-$version"
    description="ur $role $version sha256:$digest"

    found=$(aws_existing "$home" "$name") || aws_publish_die "cannot list the AMIs in $home"
    if [[ -n "$found" ]]; then
        fields=(${=found})
        [[ ${#fields} == 2 && "${fields[2]}" == "$digest" ]] ||
            aws_publish_die "$home already holds an AMI $name of other bytes; an AMI is never replaced"
        home_ami="${fields[1]}"
    else
        key="ur/$version/$digest.raw"
        "$aws" s3 cp --region "$home" --only-show-errors "$raw" "s3://$bucket/$key" || aws_publish_die "cannot upload $raw"
        task=$("$aws" ec2 import-snapshot --region "$home" --description "$description" \
            --disk-container "Format=RAW,UserBucket={S3Bucket=$bucket,S3Key=$key}" \
            --query ImportTaskId --output text) || aws_publish_die "cannot import the snapshot"
        "$aws" ec2 wait snapshot-imported --region "$home" --import-task-ids "$task" || aws_publish_die "import $task did not complete"
        snapshot=$("$aws" ec2 describe-import-snapshot-tasks --region "$home" --import-task-ids "$task" \
            --query 'ImportSnapshotTasks[0].SnapshotTaskDetail.SnapshotId' --output text) || aws_publish_die "import $task has no snapshot"
        [[ "$snapshot" =~ '^snap-[0-9a-f]+$' ]] || aws_publish_die "import $task gave \"$snapshot\""
        tpm=()
        [[ -n "${UR_CLOUD_AWS_TPM_SUPPORT:-}" ]] && tpm=(--tpm-support "$UR_CLOUD_AWS_TPM_SUPPORT")
        home_ami=$("$aws" ec2 register-image --region "$home" --name "$name" --description "$description" \
            --architecture x86_64 --boot-mode uefi --ena-support --virtualization-type hvm --imds-support v2.0 \
            --root-device-name /dev/xvda \
            --block-device-mappings "DeviceName=/dev/xvda,Ebs={SnapshotId=$snapshot,VolumeType=gp3,DeleteOnTermination=true}" \
            "${tpm[@]}" \
            --tag-specifications "ResourceType=image,Tags=[{Key=ur:sha256,Value=$digest},{Key=ur:release,Value=$version},{Key=ur:role,Value=$role}]" \
            --query ImageId --output text) || aws_publish_die "cannot register $name"
        "$aws" ec2 wait image-available --region "$home" --image-ids "$home_ami" || aws_publish_die "$home_ami did not become available"
    fi
    [[ "$home_ami" =~ '^ami-[0-9a-f]+$' ]] || aws_publish_die "$home gave AMI \"$home_ami\""
    print -r -- "$role"$'\t'"$digest"$'\t'"$home"$'\t'"$home_ami"$'\t'"$name"

    for region in "${(@)regions[2,-1]}"; do
        found=$(aws_existing "$region" "$name") || aws_publish_die "cannot list the AMIs in $region"
        if [[ -n "$found" ]]; then
            fields=(${=found})
            [[ ${#fields} == 2 && "${fields[2]}" == "$digest" ]] ||
                aws_publish_die "$region already holds an AMI $name of other bytes; an AMI is never replaced"
            ami="${fields[1]}"
        else
            ami=$("$aws" ec2 copy-image --region "$region" --source-region "$home" --source-image-id "$home_ami" \
                --name "$name" --description "$description" --copy-image-tags --query ImageId --output text) ||
                aws_publish_die "cannot copy $home_ami to $region"
            "$aws" ec2 wait image-available --region "$region" --image-ids "$ami" || aws_publish_die "$ami in $region did not become available"
        fi
        [[ "$ami" =~ '^ami-[0-9a-f]+$' ]] || aws_publish_die "$region gave AMI \"$ami\""
        print -r -- "$role"$'\t'"$digest"$'\t'"$region"$'\t'"$ami"$'\t'"$name"
    done
    ;;
share|check)
    (( $# == 3 )) || aws_publish_usage
    version="$2"
    manifest="${3:A}"
    rows=$(cloud_manifest rows -version "$version" "$manifest" aws) || aws_publish_die "$manifest is not release $version's cloud image manifest"
    [[ -n "$rows" ]] || aws_publish_die "$manifest names no AMI"
    # Every region and AMI is checked before any AMI is shared, so a refusal shares nothing.
    checked_regions=()
    for row in "${(@f)rows}"; do
        fields=("${(@ps:\t:)row}")
        (( ${#fields} == 4 )) || aws_publish_die "the manifest tool printed \"$row\""
        digest="${fields[2]}" region="${fields[3]}" ami="${fields[4]}"
        if (( ! ${checked_regions[(Ie)$region]} )); then
            state=$("$aws" ec2 get-image-block-public-access-state --region "$region" \
                --query ImageBlockPublicAccessState --output text) || aws_publish_die "cannot read $region's AMI block public access"
            [[ "$state" == unblocked ]] ||
                aws_publish_die "$region blocks public AMIs ($state); it must stay off where the wizard offers AMIs (DESIGN.md §19.11)"
            checked_regions+=("$region")
        fi
        tag=$("$aws" ec2 describe-images --region "$region" --owners self --image-ids "$ami" \
            --query 'Images[0].Tags[?Key==`ur:sha256`] | [0].Value' --output text) || aws_publish_die "$region has no AMI $ami"
        [[ "$tag" == "$digest" ]] || aws_publish_die "$ami in $region is not the image the signed manifest names"
    done
    [[ "$1" == check ]] && exit 0
    for row in "${(@f)rows}"; do
        fields=("${(@ps:\t:)row}")
        "$aws" ec2 modify-image-attribute --region "${fields[3]}" --image-id "${fields[4]}" \
            --launch-permission 'Add=[{Group=all}]' || aws_publish_die "cannot share ${fields[4]} in ${fields[3]}"
        print -r -- "shared ${fields[4]} in ${fields[3]}"
    done
    ;;
*)
    aws_publish_usage
    ;;
esac
