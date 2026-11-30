#!/usr/bin/env zsh

# Promote one rollout step without waiting for version convergence, and preserve
# Warpctl's status before reporting success.
# Config-updater, lb, transparent proxy, statusless Gossip, and unexposed Alt
# blocks cannot observe their live versions through per-block LB status routes,
# so Warpctl deliberately rejects --only-older for those services. smtpedge,
# unexposed on its two sending hosts, is classed with them, to deploy in one
# pass (§19.11, D-OPS-11).
#
# Sidecar's services are classed here ahead of their images, as §19.11 of its
# design has them, with mxedge-platform, mxedge's platform listener, staged beside
# it (QD-243). The zone's edge role, dnsedge, runs in connect's blocks and rides
# connect's staged waves (owner decisions 808, 810), and each edge host's signer
# is a service of its own, dnssigner-<host>, deployed in one pass one host at a
# time, the edges holding no NS first and each NS edge's once the stop rule holds
# (owner decision 809). The bare names dnssigner and dnsedge stay unknown.

# Q-OPS-5's stop rule: a clean canary signature and equal NS serials on the target
# release, read through every NS address and bound to connect's blocks, whose
# dnsedge answers the zone. Point DNS_ROLLOUT_CHECK at `monitor check-burn` with a
# --status-url=<private /status URL> for each connect block behind the NS
# addresses; the build supplies --service=connect --expected-version=<WARP_VERSION>.
# Before and after the canary every listed block must read ready, one at least at
# the requested version, and confirm the fresh signatures it served on every
# public NS TCP and UDP address (SIGNALS.md §30). With none set nothing can read
# them, which stops the step, as a burn state the monitor cannot read does
# (plan-OPS-small-readings #11). An operator who has checked by hand overrides by
# naming the held service in ROLLOUT_STOP_OVERRIDE.
dns_rollout_stop_check() {
    local service="$1"
    if [[ " ${ROLLOUT_STOP_OVERRIDE:-} " == *" $service "* ]]; then
        printf '%s: the stop rule is overridden by name\n' "$service" >&2
        return 0
    fi
    if [[ -z "${DNS_ROLLOUT_CHECK:-}" ]]; then
        printf '%s waits: no DNS_ROLLOUT_CHECK reads the canary signature and NS serials\n' "$service" >&2
        return 1
    fi
    local evidence line
    evidence="$(${(z)DNS_ROLLOUT_CHECK} --service=connect --expected-version="$WARP_VERSION")" || return 1
    printf '%s\n' "$evidence"
    for line in "${(@f)evidence}"; do
        [[ "$line" == "connect serving $WARP_VERSION tcp+udp dns-canary clear" ]] && return 0
    done
    printf '%s waits: no ready connect block at %s and clear canary\n' "$service" "$WARP_VERSION" >&2
    return 1
}

# Whether this release holds connect's waves and the NS edges' signers on the
# stop rule: DNSEDGE_ROLLOUT=1, which the operator sets once the env's sidecar.yml
# turns dnsedge on (QD-1458's twelfth answer). Unset, no connect block serves the
# zone, so there is nothing for the rule to read.
dns_rollout_holds() {
    [[ "${DNSEDGE_ROLLOUT:-}" == 1 ]]
}

# Whether a signer is an NS edge's: one DNS_NS_SIGNERS names.
dns_ns_signer() {
    local -a ns_signers
    ns_signers=(${(z)DNS_NS_SIGNERS:-})
    (( ${ns_signers[(Ie)$1]} ))
}

# The dns signers' services in the order the release deploys them, one a line
# (owner decision 809; QD-1458's eleventh answer): every dnssigner-<host> service
# the env's services.yml runs, as `warpctl ls config-services` lists them, the
# edges holding no NS first, in name order, then DNS_NS_SIGNERS's, the NS edges'
# signers, in its order. A name DNS_NS_SIGNERS gives that services.yml does not
# run, or gives twice, fails closed (64), and so does a release holding the zone
# with signers and no DNS_NS_SIGNERS (65), since an NS edge's signer would deploy
# unheld.
dns_signer_services() {
    local listed service
    local -a signers ns_signers ordered seen
    listed="$(warpctl ls config-services "$BUILD_ENV")" || return $?
    for service in ${(f)listed}; do
        [[ "$service" == dnssigner-?* ]] && signers+=("$service")
    done
    ns_signers=(${(z)DNS_NS_SIGNERS:-})
    for service in "${ns_signers[@]}"; do
        if (( ! ${signers[(Ie)$service]} )); then
            printf 'DNS_NS_SIGNERS names %s, which services.yml does not run\n' "$service" >&2
            return 64
        fi
        if (( ${seen[(Ie)$service]} )); then
            printf 'DNS_NS_SIGNERS names %s twice\n' "$service" >&2
            return 64
        fi
        seen+=("$service")
    done
    if dns_rollout_holds && (( ${#signers} && ! ${#ns_signers} )); then
        printf 'the dns signers wait: DNS_NS_SIGNERS names no NS edge signer while DNSEDGE_ROLLOUT=1\n' >&2
        return 65
    fi
    for service in "${(@o)signers}"; do
        (( ${ns_signers[(Ie)$service]} )) || ordered+=("$service")
    done
    ordered+=("${ns_signers[@]}")
    (( ${#ordered} == 0 )) || printf '%s\n' "${ordered[@]}"
}

# The sidecar's services, whose SLO burn gates every rollout wave they are in
# (D-OPS-9, §19.8; OPS-M3-02).
sidecar_burn_gated_services=(evs gkm sockets dns tlsedge mxedge mxedge-platform smtpedge)

# D-OPS-9's stop before a wave: SLO_BURN_CHECK names a command that takes
# --service=<svc> and exits 0 only while the service's SLOs read clear, which is
# server/cli/monitor's `monitor check-burn` with the monitor's settings. With none
# set nothing reads the burn, which stops the step, as a burn the monitor cannot
# read does (plan-OPS-small-readings #11); so does a service whose SLOs cannot be
# read yet, such as one under 30 days old. An operator who has checked by hand
# overrides by naming the service in ROLLOUT_STOP_OVERRIDE, and the override is
# posted with the rollout's messages.
warp_rollout_gate() {
    local service="$1"
    if [[ " ${ROLLOUT_STOP_OVERRIDE:-} " == *" $service "* ]]; then
        printf '%s: the SLO burn stop is overridden by name\n' "$service" >&2
        builder_message "${BUILD_ENV} ${service}: the SLO burn stop is overridden by name"
        return 0
    fi
    if [[ -z "${SLO_BURN_CHECK:-}" ]]; then
        printf '%s waits: no SLO_BURN_CHECK reads its SLO burn\n' "$service" >&2
        return 1
    fi
    ${(z)SLO_BURN_CHECK} --service="$service"
}

warp_rollout_deploy() {
    local service="$1"
    local percent="$2"
    local -a deploy_args
    local success_suffix=""
    local code

    deploy_args=(
        deploy
        "$BUILD_ENV"
        "$service"
        "$WARP_VERSION"
        "--percent=$percent"
        --timeout 0
    )
    case "$service" in
        config-updater|lb|proxy|gossip|alt)
            ;;
        smtpedge|dnssigner-?*)
            # a preflight checks the class alone; an NS edge's signer reads the
            # stop rule at deploy time while the release holds the zone
            if [[ "$service" == dnssigner-?* && "${3:-}" != preflight ]] && dns_rollout_holds && dns_ns_signer "$service" && ! dns_rollout_stop_check "$service"; then
                return 65
            fi
            deploy_args+=(--initialize-unset)
            success_suffix=" (initialize unset)"
            ;;
        mmm|evs|gkm|sockets|dns|tlsedge|mxedge|mxedge-platform)
            # Newly added blocks have no selector or old-LB status route. The
            # opt-in initializes only absent records, then recognizes this
            # release's completed initialization in later cumulative waves.
            deploy_args+=(--only-older --initialize-unset)
            success_suffix=" (only older; initialize unset)"
            ;;
        grafana|taskworker|api|connect|web|app|mcp)
            deploy_args+=(--only-older)
            success_suffix=" (only older)"
            ;;
        *)
            printf 'Unknown rollout service classification: %s\n' "$service" >&2
            return 64
            ;;
    esac

    # Preflight uses precisely the same classification and guard arguments as
    # promotion. Warpctl exits before all external writes/announcements.
    if [[ "${3:-}" = preflight ]]; then
        deploy_args+=(--preflight)
        if [[ "${4:-}" = future ]]; then deploy_args+=(--allow-missing-image); fi
    fi

    warpctl "${deploy_args[@]}"
    code=$?
    if (( code != 0 )); then
        return "$code"
    fi

    if [[ "${3:-}" = preflight ]]; then return 0; fi

    builder_message "${BUILD_ENV}[${percent}%] ${service} \`${EXTERNAL_WARP_VERSION}\` deployed${success_suffix}"
}

# Sample the rollout boundary and do not report it or advance after a failure.
warp_rollout_sample() {
    local percent="$1"
    local sampled_versions
    local code

    sampled_versions="$(warpctl ls versions "$BUILD_ENV" --sample)"
    code=$?
    if (( code != 0 )); then
        return "$code"
    fi

    builder_message "${BUILD_ENV}[${percent}%] services: \`\`\`${sampled_versions}\`\`\`"
}

# Roll out services in cumulative waves, stopping at the first failed mutation,
# status boundary, success message, or stage wait.
warp_rollout() {
    local -a staged_services
    local -a single_pass_services
    local percent
    local service

    # mmm goes first in every wave. The load balancer routes the mmm sites'
    # hostnames to mmm (vault services.yml v26), so each wave starts mmm's
    # blocks before it brings any lb onto that routing (mmm/mmm/PLAN.md).
    # A service joins a list only with its image in run.sh: without one, every
    # release's rollout would fail at that service. A sidecar service also needs
    # its block, a fragment in warp/services/sidecar-blocks/ that the owner applies
    # to the vault before these branches merge to main, since warpctl deploy stops
    # on a service with no blocks. The sidecar's take §19.11's order, mmm lb
    # taskworker api connect web app mcp dns gkm evs sockets tlsedge mxedge, each
    # joining in the milestone its block lands (plan-OPS-small-readings #12), with
    # mxedge's platform listener staged after the router (QD-243).
    staged_services=(mmm lb taskworker api connect web app mcp dns gkm evs sockets tlsedge mxedge mxedge-platform)
    # Gossip has no status route, while Alt and Proxy intentionally bypass the
    # load balancer. Without --only-older, a cumulative rollout would retag and
    # restart already selected unobservable blocks in every later wave. smtpedge,
    # host-pinned and unexposed, deploys in one pass too (D-OPS-11), and so does
    # each edge host's dns signer, host-pinned with no lb status route, after it:
    # one host at a time, the edges holding no NS first and each NS edge's once
    # the stop rule holds (owner decision 809; dns_signer_services), so a stop
    # before an NS edge's signer leaves the others deployed.
    single_pass_services=(gossip alt proxy smtpedge)
    local -a dns_signers
    local dns_signer_order
    # read before anything deploys, so a signer list that cannot be read or
    # trusted stops the release at its start
    dns_signer_order="$(dns_signer_services)" || return $?
    dns_signers=(${(f)dns_signer_order})

    warp_rollout_sample 0 || return $?

    # Request the complete config rollout before any service-image rollout.
    # run.sh builds this config-updater with --config_restart=no, so landing
    # the config restarts nothing: each block takes it with its own wave
    # below, and a block the waves skip (--only-older) takes it at its next
    # deploy (see build_config_updater in run.sh).
    warp_rollout_deploy config-updater 100 || return $?
    warp_rollout_deploy grafana 100 || return $?

    for percent in 25 50 75 100; do
        # D-OPS-9: a sidecar service burning its budget, or whose burn cannot
        # be read, stops this wave before any of it deploys; the waves before
        # it stand. The last wave also deploys the single pass, so it reads
        # that pass's sidecar services with the staged ones.
        local -a wave_services
        wave_services=("${staged_services[@]}")
        if (( percent == 100 )); then
            wave_services+=("${single_pass_services[@]}")
        fi
        for service in "${wave_services[@]}"; do
            if (( ${sidecar_burn_gated_services[(Ie)$service]} )); then
                if ! warp_rollout_gate "$service"; then
                    printf 'the %s%% wave stops: %s\n' "$percent" "$service" >&2
                    return 65
                fi
            fi
        done
        # Q-OPS-5's stop rule on every step of connect's rollout while the
        # release holds the zone (owner decision 810; QD-1458's twelfth answer):
        # the first wave reads the canary alone, connect's whole check, since no
        # block is at the release yet, and each later one the release's blocks
        # serving clean. Either stops the wave before any of it deploys.
        if dns_rollout_holds; then
            if (( percent == 25 )); then
                if ! warp_rollout_gate connect; then
                    printf 'the %s%% wave stops: connect\n' "$percent" >&2
                    return 65
                fi
            elif ! dns_rollout_stop_check connect; then
                printf 'the %s%% wave stops: connect\n' "$percent" >&2
                return 65
            fi
        fi
        for service in "${staged_services[@]}"; do
            warp_rollout_deploy "$service" "$percent" || return $?
        done

        if (( percent == 100 )); then
            for service in "${single_pass_services[@]}" "${dns_signers[@]}"; do
                warp_rollout_deploy "$service" 100 || return $?
            done
        fi

        warp_rollout_sample "$percent" || return $?
        if (( percent < 100 )); then
            sleep "$STAGE_SECONDS" || return $?
        fi
    done
}
