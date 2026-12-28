#!/usr/bin/env zsh

# Finish a rollout that held connect blocks on their old build (Connect waves
# in deploy-rollout.zsh): roll the blocks not yet on a release, one per wave,
# through every check the rollout makes, the database's, the SN25 validator's
# and the epoch freeze's among them. Only the waves' windows do not apply:
# whoever runs this chose the hour. On the builder, with no build running:
#
#   zsh -l /Users/builder/urnetwork/build/all/finish-connect-rollout.zsh <version>
#
# The rollout's own message prints the command with its path and version. It
# may be stopped between blocks and run again: blocks already on the release,
# or on a newer one, are left alone.
#
# For a release that holds the DNS zone, give it DNSEDGE_ROLLOUT=1 and the
# release's DNS_NS_SIGNERS, DNS_ROLLOUT_CHECK and SLO_BURN_CHECK: the stop rule is
# read before each block, and the DNS signers follow once every block is on the
# release. Where services.yml runs DNS signers it refuses to start until
# DNSEDGE_ROLLOUT is 1 or 0.

if (( $# != 1 )) || [[ ! "$1" =~ '^[0-9]+\.[0-9]+\.[0-9]+\+[0-9]+$' ]]; then
    print -u2 -r -- "usage: finish-connect-rollout.zsh <version, as warpctl ls versions main connect prints it>"
    exit 64
fi

export BUILD_HOME="${${(%):-%x}:A:h:h}"
export WARP_HOME="${WARP_HOME:-${BUILD_HOME:h}}"
export BUILD_ENV="${BUILD_ENV:-main}"
export WARP_VERSION="$1"
export EXTERNAL_WARP_VERSION="${1/+/-}"

# run.sh defines this one for a rollout, with its Slack copy
if (( ! $+functions[builder_message] )); then
    builder_message() {
        print -r -- "$1"
    }
fi

source "$BUILD_HOME/all/deploy-rollout.zsh" || exit $?
# a person runs this, so the release hold, which stops the daily job, doesn't
RELEASE_BY_HAND=finish-connect-rollout
dns_signer_order="$(dns_signer_services)" || exit $?
warp_rollout_connect now || exit $?
if dns_rollout_holds; then
    warp_rollout_dns_signers_after_connect ${(f)dns_signer_order}
fi
exit $?
