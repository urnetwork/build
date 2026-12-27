#!/usr/bin/env zsh
# Proves on a real account what no test here can: that a promoted release's `ur` makes a sealed computer in a person's
# own Google Cloud or AWS, stops it, starts it and deletes it, and that nothing of it is left in the account that costs
# money. The owner or the builder runs it once for each cloud after a release, on their own account.
#
#   prove-own-cloud.zsh gcp|aws <answers file>
#
# It costs money: one small machine for about 30 minutes, less than 0.20 US dollars. It says so and asks first. Making
# the computer is `ur cloud new` itself, so the person signs in to the cloud and approves the computer as anybody would,
# here on the terminal. Then the script goes on alone and asks the cloud, through the cloud's own command and not
# through ur, what is really there. If something is left at the end, or the script is stopped on the way, it says what
# and how to delete it.
#
# The answers file gets one line for each question, its name and yes or no:
#
#   made      ur made the computer and it joined the network, so its proof was taken by this device
#   sealed    the cloud says that its memory is protected, and at Google that Secure Boot is on
#   disks     it has its boot disk, its data disk and its scratch disk
#   stopped   ur stopped it, and the cloud says so
#   started   ur started it, and it is back in the network
#   deleted   ur deleted it
#   nothing   the cloud has no machine, disk, address, network, account or role of it any more
#
# ur must be signed in to a network of its own to try this with. UR names ur (default: ur on PATH), UR_GCLOUD gcloud and
# UR_AWS the AWS CLI v2, signed in to the same account. UR_PROVE_WAIT_SECONDS is how long a step may take (default 1200).
#
# exit: 0 every answer is yes; 1 one is no, or it was stopped; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

prove_die () {
    print -u2 -- "prove-own-cloud: $*"
    exit 1
}

if (( $# != 2 )) || [[ "$1" != gcp && "$1" != aws ]]; then
    print -u2 -- "usage: prove-own-cloud.zsh gcp|aws <answers file>"
    exit 64
fi
cloud="$1" answers="${2:A}"
ur="${UR:-ur}" gcloud="${UR_GCLOUD:-gcloud}" aws="${UR_AWS:-aws}"
wait_seconds="${UR_PROVE_WAIT_SECONDS:-1200}" poll_seconds="${UR_PROVE_POLL_SECONDS:-15}"
region=us-central1
[[ "$cloud" == aws ]] && region=us-east-2
[[ ! -e "$answers" ]] || prove_die "$answers is there already"

work=$(mktemp -d) || exit 1
stack=""
prove_end () {
    if [[ -n "$stack" ]]; then
        print -u2 -- "prove-own-cloud: THE COMPUTER MAY STILL BE THERE AND COST MONEY. Delete it: ur cloud delete $stack"
    fi
    rm -rf "$work"
}
trap prove_end EXIT
trap 'exit 1' INT TERM HUP

failed=0
answer () {
    print -r -- "$1 $2" >> "$answers" || prove_die "cannot write $answers"
    print -r -- "$1: $2"
    [[ "$2" == yes ]] || failed=1
}

# One value of a stack in ur's own list: the path's names, joined by dots. Without a stack: the ids of all.
stack_value () {
    "$ur" cloud --json > "$work/stacks" || return 1
    python3 -I -c '
import json, sys
stacks = json.load(open(sys.argv[1])) or []
if len(sys.argv) == 2:
    print("\n".join(stack["stack_id"] for stack in stacks))
    sys.exit(0)
for stack in stacks:
    if stack["stack_id"] == sys.argv[2]:
        for name in sys.argv[3].split("."):
            stack = (stack or {}).get(name)
        if stack in (None, "", False):
            sys.exit(1)
        print(json.dumps(stack) if isinstance(stack, (bool, dict, list)) else stack)
        sys.exit(0)
sys.exit(1)' "$work/stacks" "$@"
}

# Asks a question again until it is answered yes or the time is over.
until_so () {
    local deadline=$(( SECONDS + wait_seconds ))
    while ! "$@"; do
        (( SECONDS < deadline )) || return 1
        sleep "$poll_seconds"
    done
}

# The machine's state, as the cloud says it.
is_state () {
    local state
    if [[ "$cloud" == gcp ]]; then
        state=$("$gcloud" compute instances describe "$machine" --project "$account" --zone "$zone" --format 'value(status)') || return 1
    else
        state=$("$aws" ec2 describe-instances --region "$region" --instance-ids "$machine" --query 'Reservations[0].Instances[0].State.Name' --output text) || return 1
    fi
    [[ "$state" == "$1" ]]
}
is_running () { stack_value "$stack" running > /dev/null }

print -r -- "This makes one small sealed computer in your own account at $cloud ($region), and deletes it again after about 30"
print -r -- "minutes. The cloud bills you for it: less than 0.20 US dollars."
read -r "reply?Make it? Type yes: " || reply=""
[[ "$reply" == yes ]] || prove_die "nothing was made"

before=$(stack_value) || prove_die "ur doesn't answer; is it signed in?"
"$ur" cloud new --cloud="$cloud" --kind=agents_enclave --region="$region" --size=cpu-2 --disk=10
made=$?
after=$(stack_value) || prove_die "ur doesn't answer any more; look at your account at $cloud for a machine named ur-"
for id in "${(@f)after}"; do
    [[ -n "$id" && $'\n'"$before"$'\n' != *$'\n'"$id"$'\n'* ]] && stack="$id"
done
if [[ -z "$stack" ]]; then
    answer made no
    prove_die "ur made no computer"
fi
if (( made == 0 )) && until_so is_running; then answer made yes; else answer made no; fi

hex="${stack//-/}"
account=$(stack_value "$stack" record.resources.account) machine=$(stack_value "$stack" record.resources.names.instance)
zone=$(stack_value "$stack" record.resources.names.zone)
if [[ "$cloud" == gcp ]]; then
    seal=$("$gcloud" compute instances describe "$machine" --project "$account" --zone "$zone" \
        --format 'csv[no-heading](confidentialInstanceConfig.confidentialInstanceType,shieldedInstanceConfig.enableSecureBoot,disks.len())')
    [[ "$seal" == SEV_SNP,[Tt]rue,* || "$seal" == TDX,[Tt]rue,* ]] && answer sealed yes || answer sealed no
    [[ "${seal##*,}" == 3 ]] && answer disks yes || answer disks no
    stopped=TERMINATED
else
    seal=$("$aws" ec2 describe-instances --region "$region" --instance-ids "$machine" \
        --query 'Reservations[0].Instances[0].[CpuOptions.AmdSevSnp,length(BlockDeviceMappings)]' --output text)
    [[ "$seal" == enabled$'\t'* ]] && answer sealed yes || answer sealed no
    [[ "${seal##*$'\t'}" == 3 ]] && answer disks yes || answer disks no
    stopped=stopped
fi

"$ur" cloud stop "$stack" && until_so is_state "$stopped" && answer stopped yes || answer stopped no
"$ur" cloud start "$stack" && until_so is_running && answer started yes || answer started no
print -r -- "Now ur deletes it. It shows what the cloud has, and asks you."
"$ur" cloud delete "$stack" && answer deleted yes || answer deleted no

# What the account still holds under the stack's own names, a line each. A question that the cloud doesn't answer counts
# as something left.
left () {
    local short="ur-${hex[1,26]}"
    if [[ "$cloud" == gcp ]]; then
        local kind
        for kind in instances disks addresses networks 'networks subnets' firewall-rules; do
            "$gcloud" compute ${=kind} list --project "$account" --filter "name~^ur-$hex" --format "value[separator=' '](kind,name)" || print -r -- "$kind: no answer"
        done
        "$gcloud" iam service-accounts list --project "$account" --filter "email~^$short" --format 'value(email)' || print -r -- "service accounts: no answer"
        "$gcloud" iam workload-identity-pools list --project "$account" --location global --filter "name~$short AND state=ACTIVE" --format 'value(name)' || print -r -- "pools: no answer"
        "$gcloud" iam roles list --project "$account" --filter "name~$hex" --format 'value(name)' || print -r -- "roles: no answer"
    else
        local tag="Name=tag:ur:stack,Values=$hex"
        "$aws" ec2 describe-instances --region "$region" --filters "$tag" Name=instance-state-name,Values=pending,running,stopping,stopped --query 'Reservations[].Instances[].[InstanceId]' --output text || print -r -- "instances: no answer"
        "$aws" ec2 describe-volumes --region "$region" --filters "$tag" --query 'Volumes[].[VolumeId]' --output text || print -r -- "volumes: no answer"
        "$aws" ec2 describe-addresses --region "$region" --filters "$tag" --query 'Addresses[].[AllocationId]' --output text || print -r -- "addresses: no answer"
        "$aws" ec2 describe-vpcs --region "$region" --filters "$tag" --query 'Vpcs[].[VpcId]' --output text || print -r -- "networks: no answer"
        "$aws" ec2 describe-security-groups --region "$region" --filters "$tag" --query 'SecurityGroups[].[GroupId]' --output text || print -r -- "groups: no answer"
        "$aws" ec2 describe-launch-templates --region "$region" --filters "$tag" --query 'LaunchTemplates[].[LaunchTemplateId]' --output text || print -r -- "launch templates: no answer"
        "$aws" cloudformation list-stacks --region "$region" --query "StackSummaries[?StackName=='ur-$hex' && StackStatus!='DELETE_COMPLETE'].[StackName]" --output text || print -r -- "stacks: no answer"
        "$aws" iam list-roles --query "Roles[?RoleName=='ur-$hex-devices'].[RoleName]" --output text || print -r -- "roles: no answer"
        "$aws" rolesanywhere list-trust-anchors --region "$region" --query "trustAnchors[?contains(name, '$hex')].[name]" --output text || print -r -- "trust anchors: no answer"
        "$aws" rolesanywhere list-profiles --region "$region" --query "profiles[?contains(name, '$hex')].[name]" --output text || print -r -- "profiles: no answer"
    fi
}
is_empty () {
    left > "$work/left"
    [[ ! -s "$work/left" ]]
}
if until_so is_empty; then
    answer nothing yes
    stack=""
else
    answer nothing no
    print -u2 -r -- "still in your account:"
    print -u2 -r -- "$(<"$work/left")"
fi
(( failed )) && prove_die "not every answer is yes; send $answers to the builder"
print -r -- "every answer is yes: $answers"
