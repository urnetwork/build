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
warp_rollout_connect now
exit $?
