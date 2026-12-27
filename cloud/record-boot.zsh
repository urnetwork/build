#!/usr/bin/env zsh
# Starts a release's private enclave image at Google once for each machine type it is offered on, and records what the
# machine measured, before anybody signs the release (sidecar's enclave_recorded_boot.go; DESIGN-COMPUTE.md §11.3).
# Google's firmware is Google's, so only a machine at Google shows what it measures. The records are input for
# `gcpmeasure rows`, which writes a row only where the registers follow from the image itself.
#
#   record-boot.zsh [--yes] <version> <roothash file> <gcp-enclave-shapes.txt> <folder>
#
# It costs money: each boot is a machine for about 10 minutes, together less than 1 US dollar for the shapes of
# gcp-enclave-shapes.txt. It says so and asks first; --yes answers. Each machine is the one that the apps make, but it
# belongs to nobody's network: its guest writes its evidence to the console and ends. Every machine is deleted with its
# three disks, also after a failure or Ctrl-C, and at the end the script asks Google whether anything is left. A folder
# with some of the records is gone on with.
#
# <folder>/<machine type>.<n>.json is one record; a failed boot's console stays beside it as .console.
#
# UR_CLOUD_GCP_PROJECT names the publishing project, which holds the private image. UR_CLOUD_GCP_RECORD_ZONE names a
# zone with these machine types (default us-central1-a) and UR_CLOUD_GCP_RECORD_NETWORK a network of the project with a
# subnetwork in every region (default default). UR_ENCLAVE_RECORD names a built ur-enclave-record (default: go run of
# sidecar's cmd/ur-enclave-record beside build). UR_GCLOUD and UR_CURL name gcloud and curl. UR_RECORD_WAIT_SECONDS is
# how long a boot may take (default 1500: the guest wipes 32 GiB of scratch first). Only the owner or the builder runs
# this.
#
# exit: 0 every record is there and nothing is left; 1 refused or failed; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

record_die () {
    print -u2 -- "record-boot: $*"
    exit 1
}

record_usage () {
    print -u2 -- "usage: record-boot.zsh [--yes] <version> <roothash file> <gcp-enclave-shapes.txt> <folder>"
    exit 64
}

script_dir="${0:A:h}"
yes=0
if [[ "${1:-}" == --yes ]]; then
    yes=1
    shift
fi
(( $# == 4 )) || record_usage
version="$1" root_file="${2:A}" shapes_file="${3:A}" folder="${4:A}"
gcloud="${UR_GCLOUD:-gcloud}" curl="${UR_CURL:-curl}"
zone="${UR_CLOUD_GCP_RECORD_ZONE:-us-central1-a}" network="${UR_CLOUD_GCP_RECORD_NETWORK:-default}"
project="${UR_CLOUD_GCP_PROJECT:-}"
wait_seconds="${UR_RECORD_WAIT_SECONDS:-1500}" poll_seconds="${UR_RECORD_POLL_SECONDS:-15}"

[[ "$version" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || record_die "$version is not a release version yyyy.m.d-code"
[[ -n "$project" ]] || record_die "UR_CLOUD_GCP_PROJECT must name the publishing project"
[[ -d "$folder" ]] || record_die "$folder is no folder"
root=$(<"$root_file") || record_die "cannot read $root_file"
[[ "$root" =~ '^[0-9a-f]{64}$' ]] || record_die "$root_file is no dm-verity root"
image="ur-enclave-${version//./-}"

recorder () {
    if [[ -n "${UR_ENCLAVE_RECORD:-}" ]]; then
        "$UR_ENCLAVE_RECORD" "$@"
    else
        (cd "$script_dir/../../sidecar" && go run ./cmd/ur-enclave-record "$@")
    fi
}

# What is to be recorded and isn't yet: machine type and number.
boots=()
while read -r machine_type vcpus cpu rest; do
    [[ -z "$machine_type" || "$machine_type" == \#* ]] && continue
    case "$cpu" in
        snp) count=1 ;;
        tdx) count=2 ;;
        *) record_die "$shapes_file: \"$machine_type $vcpus $cpu\" is no shape" ;;
    esac
    [[ "$machine_type" =~ '^[a-z][a-z0-9]*-[a-z]+-[0-9]+$' && -z "$rest" ]] || record_die "$shapes_file: \"$machine_type\" is no machine type"
    for (( n = 1; n <= count; n++ )); do
        [[ -s "$folder/$machine_type.$n.json" ]] || boots+=("$machine_type $n")
    done
done < "$shapes_file"
if (( ${#boots} == 0 )); then
    print -r -- "every boot is recorded"
    exit 0
fi

"$gcloud" compute images describe "$image" --project "$project" --format 'value(name)' > /dev/null ||
    record_die "$project has no image $image; import it first (gcp-publish.zsh import)"

print -r -- "This starts ${#boots} machines in $project, one after another, for about 10 minutes each. Google bills them to"
print -r -- "that project: together less than 1 US dollar. Each is deleted with its disks as soon as it is read."
if (( ! yes )); then
    read -r "answer?Start them? Type yes: " || answer=""
    [[ "$answer" == yes ]] || record_die "nothing was started"
fi

work=$(mktemp -d) || exit 1
running=""

# Deletes the machine that runs, if one does, and its disks with it. Only Google's own answer that there is none counts.
record_end_machine () {
    local left
    [[ -n "$running" ]] || return 0
    "$gcloud" compute instances delete "$running" --project "$project" --zone "$zone" --delete-disks all --quiet > /dev/null 2> "$work/delete"
    if ! left=$("$gcloud" compute instances list --project "$project" --filter "name=$running" --format 'value(name)') || [[ -n "$left" ]]; then
        print -u2 -r -- "$(<"$work/delete")"
        print -u2 -- "record-boot: $running MAY STILL BE THERE AND COST MONEY. Delete it: https://console.cloud.google.com/compute/instances?project=$project"
        return 1
    fi
    running=""
}

record_cleanup () {
    record_end_machine
    rm -rf "$work"
}
trap record_cleanup EXIT
trap 'exit 1' INT TERM HUP

for boot in "${boots[@]}"; do
    machine_type="${boot% *}" n="${boot#* }"
    launch="$work/$machine_type.$n"
    mkdir "$launch" || exit 1
    recorder launch gcp "$version" "$root" "$launch" || record_die "cannot write a launch"
    name="ur-boot-$(date -u +%m%d%H%M%S)-$machine_type-$n"
    recorder machine gcp "$project" "$zone" "$machine_type" "$name" "$image" "$network" "$launch" > "$work/machine.json" ||
        record_die "cannot describe the machine"
    print -r -- "$machine_type, boot $n: starts"
    # from here on it may be there, whatever the answer says
    running="$name"
    token=$("$gcloud" auth print-access-token) || record_die "gcloud isn't signed in"
    # the token goes through a pipe and never into the arguments
    "$curl" --silent --show-error --fail-with-body --output "$work/answer" --config <(print -r -- "header = \"Authorization: Bearer $token\"") \
        --header 'Content-Type: application/json' --data-binary "@$work/machine.json" \
        "https://compute.googleapis.com/compute/v1/projects/$project/zones/$zone/instances" || {
        print -u2 -r -- "$(<"$work/answer")"
        record_die "Google didn't make the machine"
    }
    read_it=0
    deadline=$(( SECONDS + wait_seconds ))
    while (( SECONDS < deadline )); do
        sleep "$poll_seconds"
        "$gcloud" compute instances get-serial-port-output "$name" --project "$project" --zone "$zone" --port 1 > "$work/console" 2> /dev/null || continue
        if recorder read gcp "$launch" "$work/console" > "$work/record" 2> "$work/refused"; then
            read_it=1
            break
        fi
    done
    if (( ! read_it )); then
        cp "$work/console" "$folder/$machine_type.$n.console" 2> /dev/null
        [[ -s "$work/refused" ]] && print -u2 -r -- "$(<"$work/refused")"
        record_die "$machine_type wrote no evidence in $wait_seconds seconds; its console is $folder/$machine_type.$n.console"
    fi
    record_end_machine || exit 1
    mv "$work/record" "$folder/$machine_type.$n.json" || exit 1
    print -r -- "$machine_type, boot $n: recorded, and the machine is deleted"
done

for kind in instances disks; do
    left=$("$gcloud" compute "$kind" list --project "$project" --filter 'name~^ur-boot-' --format 'value(name)') || record_die "cannot ask Google what is left"
    [[ -z "$left" ]] || record_die "STILL THERE AND COSTING MONEY in $project ($kind): $left"
done
print -r -- "every boot is recorded, and nothing of it is left in $project"
