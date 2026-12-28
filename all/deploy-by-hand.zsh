#!/usr/bin/env zsh

# Put a release out by hand, one step at a time, through the checks that a
# release's own rollout makes: the validator-idle gate, the epoch freeze, the
# SLO burn, each service's deploy flags and the connect waves. For a release
# that was built with `build.sh --build-held`, on the builder, with no build
# running:
#
#   zsh -l /Users/builder/urnetwork/build/all/deploy-by-hand.zsh <version> <step>
#
# A step is one of
#   database                 the Main migration, then the Grafana defaults
#   <service> [<service>..]  these, in this order, in the waves 25, 50, 75 and
#                            100% with STAGE_SECONDS between them
#   config-updater, grafana, gossip, smtpedge, searchsigner or
#   dnssigner-<host>         that one alone, at once
#   connect                  that one alone, one block per wave
#
# A step that stopped may be run again: what is on the release already is left
# alone or set to the same version. The release hold doesn't stop these steps.
# The settings of a rollout count here too: ROLLOUT_STOP_OVERRIDE,
# SLO_BURN_CHECK, DNSEDGE_ROLLOUT, DNS_NS_SIGNERS and DNS_ROLLOUT_CHECK.

if (( $# < 2 )) || [[ ! "$1" =~ '^[0-9]+\.[0-9]+\.[0-9]+\+[0-9]+$' ]]; then
    print -u2 -r -- "usage: deploy-by-hand.zsh <version, as warpctl ls versions main api prints it> database | <service>..."
    exit 64
fi

export BUILD_HOME="${${(%):-%x}:A:h:h}"
export WARP_HOME="${WARP_HOME:-${BUILD_HOME:h}}"
export BUILD_ENV="${BUILD_ENV:-main}"
export WARP_VERSION="$1"
export EXTERNAL_WARP_VERSION="${1/+/-}"
export STAGE_SECONDS="${STAGE_SECONDS:-600}"
unset WARP_SKIP_DEPLOY
shift

if (( ! $+functions[builder_message] )); then
    builder_message() {
        print -r -- "$1"
    }
fi

source "$BUILD_HOME/all/deploy-rollout.zsh" || exit $?
source "$BUILD_HOME/all/release-preflight.zsh" || exit $?
RELEASE_BY_HAND=deploy-by-hand

if [[ "$1" = database ]]; then
    if (( $# != 1 )); then
        print -u2 -r -- 'deploy-by-hand.zsh: database is a step of its own'
        exit 64
    fi
    major="${WARP_VERSION%%.*}"
    server_dir="$BUILD_HOME/server"
    (( major < 2 )) || server_dir="$server_dir/v$major"
    # the release writes its version into its modules' requirements, so another
    # release's program cannot pass for this one's
    if ! grep -qF -- " v$EXTERNAL_WARP_VERSION" "$server_dir/go.mod" 2>/dev/null; then
        print -u2 -r -- "deploy-by-hand.zsh: $server_dir is not the server of $EXTERNAL_WARP_VERSION; run this before the next build"
        exit 66
    fi
    control_dir="$server_dir/bringyourctl"
    control="$control_dir/build/$(go env GOOS)/$(go env GOARCH)/bringyourctl" || exit $?
    epoch_freeze_gate 'Main db migrate' close || exit $?
    # as run.sh does here: config-updater's image of a held release is not built
    release_preflight "$control_dir" "$control" future || exit $?
    BRINGYOURCTL_BINARY="$control" "$control_dir/run-main-lan.sh" db migrate || exit $?
    BRINGYOURCTL_BINARY="$control" "$control_dir/run-main-lan.sh" grafana load-defaults || exit $?
    builder_message "${BUILD_ENV} database and Grafana defaults \`${EXTERNAL_WARP_VERSION}\` done"
    exit 0
fi

for service in "$@"; do
    case "$service" in
        config-updater|grafana|gossip|smtpedge|searchsigner|dnssigner-?*|connect|database)
            if (( $# != 1 )); then
                print -u2 -r -- "deploy-by-hand.zsh: $service is a step of its own"
                exit 64
            fi
            ;;
    esac
done
# every service's class and image, before the first one changes
for service in "$@"; do
    warp_rollout_deploy "$service" 100 preflight images || exit $?
done

by_hand_burn_gates() {
    local service
    for service in "$@"; do
        (( ${sidecar_burn_gated_services[(Ie)$service]} )) || continue
        warp_rollout_gate "$service" || return 65
    done
}

case "$1" in
    connect)
        warp_rollout_connect now
        exit $?
        ;;
    config-updater|grafana|gossip|smtpedge|searchsigner|dnssigner-?*)
        by_hand_burn_gates "$1" || exit $?
        warp_rollout_deploy "$1" 100 || exit $?
        if [[ "$1" = config-updater ]]; then
            warp_rollout_config_wait || exit $?
        fi
        ;;
    *)
        for percent in 25 50 75 100; do
            by_hand_burn_gates "$@" || exit $?
            for service in "$@"; do
                warp_rollout_deploy "$service" "$percent" || exit $?
            done
            warp_rollout_sample "$percent" || exit $?
            if (( percent < 100 )); then
                sleep "$STAGE_SECONDS" || exit $?
            fi
        done
        ;;
esac
