#!/usr/bin/env zsh

# SN25 validator-idle gate.
#
# The SN25 validator runs a scoring pass after every native-epoch boundary
# (every 360 blocks from block 9423802, about 72 minutes). The pass reads and
# writes through the api, and service restarts on the edge hosts while it runs
# have failed it; a failed pass costs a retry. So every deploy that restarts
# edge services starts only while the validator reads idle:
#   - its newest intent is the current native epoch's and reads finalized or
#     applied (the pass is over), and
#   - at least 15 minutes remain to the next boundary, so the restarts settle
#     before the next pass.
# The intent comes from the validator's health gauges in Mimir, read through
# Grafana with the vault's Grafana admin credential (the release preflight's
# credential); the head comes from the public Finney RPC.
#
# Gauges that cannot be read, are stale, or hold no intent are read again for
# 10 minutes (Grafana's own deploy, just before the waves, interrupts them for
# a few), then the gate falls back to boundary timing alone: no deploy in the
# first 45 minutes after a boundary or the last 15 before one. An unreadable
# chain head, or a validator that never reads idle, keeps the gate waiting;
# after 80 minutes (a cycle and a margin) it gives up with a warning, and the
# later gates in this rollout do not wait again until the validator reads
# idle, so a broken signal delays a release by at most one cap.
# The SN25 epoch close freeze (epoch-freeze.zsh, beside this file): no
# promotion that restarts a service from two hours before a settlement
# epoch's boundary (four for the taskworker) until the ended epoch's root is
# committed. Each gated promotion checks it after the validator-idle gate.
source "${${(%):-%x}:A:h}/epoch-freeze.zsh" || return $?

VALIDATOR_IDLE_RPC_URL='https://lite.chain.opentensor.ai'
VALIDATOR_IDLE_ORIGIN_BLOCK=9423802
VALIDATOR_IDLE_ORIGIN_EPOCH=26111
VALIDATOR_IDLE_EPOCH_BLOCKS=360
VALIDATOR_IDLE_BLOCK_SECONDS=12
VALIDATOR_IDLE_MARGIN_SECONDS=900
VALIDATOR_IDLE_BUSY_SECONDS=2700
VALIDATOR_IDLE_SAMPLE_MAX_AGE_SECONDS=300
VALIDATOR_IDLE_RETRY_SECONDS=600
VALIDATOR_IDLE_POLL_SECONDS=60
VALIDATOR_IDLE_CAP_SECONDS=4800
# set to the deploy a gate gave up before; cleared when the validator reads idle
VALIDATOR_IDLE_GAVE_UP=""
# when the gauges were first found unusable; cleared by a usable reading
VALIDATOR_IDLE_UNUSABLE_SINCE=""
# set once a gate has reported an opening, so only the rollout's first quiet
# opening goes to Slack
VALIDATOR_IDLE_REPORTED=""
# set while the gate falls back to boundary timing, so the fallback is
# announced once per stretch rather than at every deploy
VALIDATOR_IDLE_TIMING_ONLY=""

validator_idle_now() {
    date -u +%s
}

# REPLY: the chain head from the public RPC (eth_blockNumber, as
# `cast block-number` reads it), or why it is unreadable.
validator_idle_chain_head() {
    local response hex
    local -i code
    response=$(curl -sS --fail --max-time 20 -X POST \
        -H 'Content-Type: application/json' \
        --data '{"jsonrpc":"2.0","method":"eth_blockNumber","params":[],"id":1}' \
        "$VALIDATOR_IDLE_RPC_URL" 2>/dev/null)
    code=$?
    if (( code != 0 )); then
        REPLY="the chain head is unreadable (RPC curl exit $code)"
        return 1
    fi
    hex=$(print -r -- "$response" | jq -r '.result // empty' 2>/dev/null)
    if [[ ! "$hex" =~ '^0x[0-9a-fA-F]{1,15}$' ]]; then
        REPLY="the chain head is unreadable (no block number in the RPC answer)"
        return 1
    fi
    REPLY=$(( 16#${hex#0x} ))
}

# Print the Prometheus answer to the instant query $1, read through Grafana's
# Mimir datasource. The credential helper writes the authorization header to
# curl's stdin, so the password is in no argument or variable. Exit 64 when the
# credential is unreadable, otherwise curl's exit.
validator_idle_prometheus() {
    local helper="${BUILD_HOME:-}/all/grafana-curl-auth.py"
    local vault="${WARP_VAULT_HOME:-${WARP_HOME:-}/vault}"
    local -a vault_files
    vault_files=("$vault/grafana.yml" "$vault/$BUILD_ENV/grafana.yml" "$vault/all/grafana.yml")
    python3 -I -B "$helper" --check "${vault_files[@]}" 2>/dev/null || return 64
    python3 -I -B "$helper" "${vault_files[@]}" 2>/dev/null |
        curl -sS --fail --max-time 20 --config - --get \
            --data-urlencode "query=$1" \
            "https://${BUILD_ENV}-grafana.bringyour.com/api/datasources/proxy/uid/warp-mimir/api/v1/query" \
            2>/dev/null
}

# Read the validator's health gauges. On success reply=(intent_epoch
# intent_status); otherwise REPLY says why the intent cannot be used.
validator_idle_intent() {
    local now="$1"
    local answer lines line name value
    local -a fields hosts unique_hosts
    local -A gauges
    local -i code age
    answer=$(validator_idle_prometheus "{__name__=~\"urnetwork_sn_validator_(intent_status|intent_native_epoch|progress_ok|sample_timestamp_seconds)\",env=\"${BUILD_ENV}\"}")
    code=$?
    if (( code == 64 )); then
        REPLY="the Grafana admin credential is unreadable"
        return 1
    elif (( code != 0 )); then
        REPLY="the validator's gauges are unreadable (Grafana curl exit $code)"
        return 1
    fi
    lines=$(print -r -- "$answer" | jq -r 'if .status == "success" then .data.result[] | [.metric.__name__, (.metric.host // ""), (.value[1] // "")] | @tsv else error("query failed") end' 2>/dev/null)
    if (( $? != 0 )); then
        REPLY="the validator's gauges are unreadable (not a Prometheus answer)"
        return 1
    fi
    hosts=()
    for line in "${(@f)lines}"; do
        [[ -n "$line" ]] || continue
        fields=("${(@ps:\t:)line}")
        name="${fields[1]#urnetwork_sn_validator_}"
        if [[ -n "${gauges[$name]:-}" ]]; then
            REPLY="the validator's gauges are ambiguous (two $name series)"
            return 1
        fi
        gauges[$name]="${fields[3]:-}"
        hosts+=("${fields[2]:-}")
    done
    unique_hosts=("${(@u)hosts}")
    if (( ${#unique_hosts} > 1 )); then
        REPLY="the validator's gauges are ambiguous (more than one host reports them)"
        return 1
    fi
    value="${gauges[sample_timestamp_seconds]:-}"
    if [[ ! "$value" =~ '^[0-9]+(\.[0-9]+)?$' ]]; then
        REPLY="the validator reports no health sample"
        return 1
    fi
    age=$(( now - ${value%%.*} ))
    if (( age > VALIDATOR_IDLE_SAMPLE_MAX_AGE_SECONDS )); then
        REPLY="the validator's health sample is ${age} s old"
        return 1
    fi
    if [[ "${gauges[progress_ok]:-}" != 1 ]]; then
        REPLY="the validator's progress file is not fresh (progress_ok ${gauges[progress_ok]:-absent})"
        return 1
    fi
    if [[ ! "${gauges[intent_native_epoch]:-}" =~ '^[0-9]+$' || ! "${gauges[intent_status]:-}" =~ '^-?[0-9]+$' ]]; then
        REPLY="the validator reports no intent"
        return 1
    fi
    reply=("${gauges[intent_native_epoch]}" "${gauges[intent_status]}")
}

validator_idle_status_name() {
    case "$1" in
        1) REPLY=pending ;;
        2) REPLY=finalized ;;
        3) REPLY=applied ;;
        4) REPLY=failed ;;
        *) REPLY="status $1" ;;
    esac
}

# One reading. Sets validator_idle_state (open, wait), validator_idle_reason,
# and validator_idle_signal: intent when the gauges decided, retry while
# unusable gauges are read again, timing when boundary timing decided in their
# place (validator_idle_timing_reason says why), empty when the reading
# stopped before the gauges.
validator_idle_check() {
    local -i now head offset epoch into left since_min left_min intent_epoch intent_status
    local status_name
    validator_idle_signal=""
    validator_idle_timing_reason=""
    now=$(validator_idle_now)
    if ! validator_idle_chain_head; then
        validator_idle_state=wait
        validator_idle_reason="$REPLY"
        return 0
    fi
    head=$REPLY
    offset=$(( head - VALIDATOR_IDLE_ORIGIN_BLOCK ))
    if (( offset <= 0 )); then
        validator_idle_state=wait
        validator_idle_reason="the chain head ${head} is before the native-epoch origin"
        return 0
    fi
    # Native epoch E ends at block 9423802 + 360 * (E - 26111); the boundary
    # block itself is the last block of the ending epoch.
    epoch=$(( VALIDATOR_IDLE_ORIGIN_EPOCH + (offset + VALIDATOR_IDLE_EPOCH_BLOCKS - 1) / VALIDATOR_IDLE_EPOCH_BLOCKS ))
    left=$(( (VALIDATOR_IDLE_EPOCH_BLOCKS - offset % VALIDATOR_IDLE_EPOCH_BLOCKS) % VALIDATOR_IDLE_EPOCH_BLOCKS ))
    into=$(( VALIDATOR_IDLE_EPOCH_BLOCKS - left ))
    since_min=$(( into * VALIDATOR_IDLE_BLOCK_SECONDS / 60 ))
    left_min=$(( left * VALIDATOR_IDLE_BLOCK_SECONDS / 60 ))
    if (( left * VALIDATOR_IDLE_BLOCK_SECONDS < VALIDATOR_IDLE_MARGIN_SECONDS )); then
        validator_idle_state=wait
        validator_idle_reason="${left_min} min to the next native-epoch boundary (native epoch ${epoch}, head ${head})"
        return 0
    fi
    if validator_idle_intent "$now"; then
        validator_idle_signal=intent
        VALIDATOR_IDLE_UNUSABLE_SINCE=""
        intent_epoch=${reply[1]}
        intent_status=${reply[2]}
        validator_idle_status_name "$intent_status"
        status_name="$REPLY"
        if (( intent_epoch == epoch && (intent_status == 2 || intent_status == 3) )); then
            validator_idle_state=open
            validator_idle_reason="intent ${intent_epoch} ${status_name}, ${left_min} min to the next boundary (head ${head})"
        else
            validator_idle_state=wait
            validator_idle_reason="validator busy: newest intent ${intent_epoch} ${status_name}, native epoch ${epoch} began ${since_min} min ago (head ${head})"
        fi
        return 0
    fi
    [[ -n "$VALIDATOR_IDLE_UNUSABLE_SINCE" ]] || VALIDATOR_IDLE_UNUSABLE_SINCE=$now
    if (( now - VALIDATOR_IDLE_UNUSABLE_SINCE < VALIDATOR_IDLE_RETRY_SECONDS )); then
        validator_idle_signal=retry
        validator_idle_state=wait
        validator_idle_reason="${REPLY}; reading again for up to $(( VALIDATOR_IDLE_RETRY_SECONDS / 60 )) min before gating on boundary timing alone (native epoch ${epoch} began ${since_min} min ago, head ${head})"
        return 0
    fi
    validator_idle_signal=timing
    validator_idle_timing_reason="$REPLY"
    if (( into * VALIDATOR_IDLE_BLOCK_SECONDS >= VALIDATOR_IDLE_BUSY_SECONDS )); then
        validator_idle_state=open
        validator_idle_reason="${REPLY}; boundary timing: native epoch ${epoch} began ${since_min} min ago, ${left_min} min to the next boundary (head ${head})"
    else
        validator_idle_state=wait
        validator_idle_reason="${REPLY}; boundary timing: native epoch ${epoch} began only ${since_min} min ago (head ${head})"
    fi
}

# Wait until the validator reads idle before deploying $1 at $2 percent.
# Returns nonzero only when a wait is interrupted.
validator_idle_gate() {
    local service="$1"
    local percent="$2"
    local label="${BUILD_ENV}[${percent}%] ${service}"
    local -i started now waited announced=0
    started=$(validator_idle_now)
    while true; do
        validator_idle_check
        if [[ "$validator_idle_signal" = timing ]]; then
            if [[ -z "$VALIDATOR_IDLE_TIMING_ONLY" ]]; then
                builder_message "warning: the validator-idle gate cannot use the SN25 validator's intent (${validator_idle_timing_reason}); it gates on native-epoch timing alone: no deploy in the first $(( VALIDATOR_IDLE_BUSY_SECONDS / 60 )) min after a boundary or the last $(( VALIDATOR_IDLE_MARGIN_SECONDS / 60 )) min before one"
            fi
            VALIDATOR_IDLE_TIMING_ONLY="$validator_idle_timing_reason"
        elif [[ "$validator_idle_signal" = intent ]]; then
            VALIDATOR_IDLE_TIMING_ONLY=""
        fi
        now=$(validator_idle_now)
        waited=$(( now - started ))
        if [[ "$validator_idle_state" = open ]]; then
            if [[ -n "$VALIDATOR_IDLE_GAVE_UP" ]]; then
                VALIDATOR_IDLE_GAVE_UP=""
                builder_message "${label}: the validator-idle gate is armed again: ${validator_idle_reason}"
            elif (( announced )); then
                builder_message "${label}: SN25 validator idle after $(( (waited + 59) / 60 )) min: ${validator_idle_reason}"
            elif [[ -z "$VALIDATOR_IDLE_REPORTED" ]]; then
                builder_message "${label}: SN25 validator idle: ${validator_idle_reason}"
            else
                print -r -- "${label}: SN25 validator idle: ${validator_idle_reason}"
            fi
            VALIDATOR_IDLE_REPORTED=yes
            return 0
        fi
        if [[ -n "$VALIDATOR_IDLE_GAVE_UP" ]]; then
            builder_message "warning: ${label} deploys without the validator-idle gate, which gave up before ${VALIDATOR_IDLE_GAVE_UP}: ${validator_idle_reason}"
            return 0
        fi
        if (( waited >= VALIDATOR_IDLE_CAP_SECONDS )); then
            VALIDATOR_IDLE_GAVE_UP="$label"
            builder_message "warning: the validator-idle gate gave up after $(( waited / 60 )) min before ${label}: ${validator_idle_reason}. The rollout goes on, and later deploys do not wait until the validator reads idle again."
            return 0
        fi
        if (( ! announced )); then
            announced=1
            builder_message "${label}: waiting for the SN25 validator to go idle: ${validator_idle_reason}"
        else
            print -r -- "${label}: still waiting for the SN25 validator ($(( waited / 60 )) min): ${validator_idle_reason}"
        fi
        sleep "$VALIDATOR_IDLE_POLL_SECONDS" || return $?
    done
}

# The gates of one promotion: the validator-idle gate, then the epoch freeze,
# the last check before the deploy. A freeze that made the step wait may have
# outlasted the validator's idle stretch, so both are read again after it.
warp_rollout_gates() {
    local service="$1"
    local percent="$2"
    local scope=""
    # the taskworker runs the settlement close
    [[ "$service" = taskworker ]] && scope=close
    while true; do
        validator_idle_gate "$service" "$percent" || return $?
        epoch_freeze_gate "${BUILD_ENV}[${percent}%] ${service}" "$scope" || return $?
        (( epoch_freeze_waited )) || return 0
    done
}

# Promote one rollout step without waiting for version convergence, and preserve
# Warpctl's status before reporting success.
# Config-updater, lb, transparent proxy, and statusless Gossip blocks cannot
# observe their live versions through per-block LB status routes, so Warpctl
# deliberately rejects --only-older for those services. smtpedge, unexposed on
# its two sending hosts, is classed with them, to deploy in one pass (§19.11,
# D-OPS-11).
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

# Every promotion except config-updater's waits for the validator-idle gate
# and the epoch freeze (warp_rollout_gates); preflight never does.
warp_rollout_deploy() {
    local service="$1"
    local percent="$2"
    local -a deploy_args
    local success_suffix=""
    local gated=yes
    local code output

    deploy_args=(
        deploy
        "$BUILD_ENV"
        "$service"
        "$WARP_VERSION"
        "--percent=$percent"
        --timeout 0
    )
    case "$service" in
        config-updater)
            # run.sh builds it with --config_restart=no: landing the config
            # restarts no block, so it needs no validator-idle gate.
            gated=no
            ;;
        lb|proxy|gossip)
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
    elif [[ "$gated" = yes ]]; then
        warp_rollout_gates "$service" "$percent" || return $?
    fi

    if [[ "$service" = config-updater && "${3:-}" != preflight ]]; then
        # its output names the hosts that warp_rollout_config_wait waits for
        output=$(warpctl "${deploy_args[@]}" 2>&1)
        code=$?
        print -r -- "$output"
        warp_rollout_config_blocks "$output"
    else
        warpctl "${deploy_args[@]}"
        code=$?
    fi
    if (( code != 0 )); then
        return "$code"
    fi

    if [[ "${3:-}" = preflight ]]; then return 0; fi

    builder_message "${BUILD_ENV}[${percent}%] ${service} \`${EXTERNAL_WARP_VERSION}\` deployed${success_suffix}"
}

# The release's config on every host before the first wave. A config with the
# models in it takes a host minutes, and a block that starts before it restarts
# once more when it arrives (warp's holdConfigVersion), past the validator-idle
# gate and the epoch freeze.
#
# config-updater has one block a host and no status route, so each host's own
# log says how it went, in one closing line for each version (warp's
# config-updater/main.go):
#   Config version <version> is complete.
#   Config version <version> failed: <reason>
# The line stays true, so one from an earlier run of the same release counts: a
# host that has the version starts no updater for it again.
ROLLOUT_CONFIG_POLL_SECONDS=20
ROLLOUT_CONFIG_CAP_SECONDS=1800
ROLLOUT_CONFIG_LOOKBACK=72h
# the blocks that config-updater's promotion named, one a host
ROLLOUT_CONFIG_BLOCKS=()

# Read the blocks from the output of config-updater's `warpctl deploy`, which
# names each as "Deployed <image> -> <image>:<block>-latest".
warp_rollout_config_blocks() {
    local line
    local -a match mbegin mend
    ROLLOUT_CONFIG_BLOCKS=()
    for line in "${(@f)1}"; do
        if [[ "$line" =~ 'Deployed [^ ]+ -> [^ ]+:([A-Za-z0-9._-]+)-latest$' ]]; then
            ROLLOUT_CONFIG_BLOCKS+=("$match[1]")
        fi
    done
    ROLLOUT_CONFIG_BLOCKS=("${(@u)ROLLOUT_CONFIG_BLOCKS}")
}

# Set reply to the last line that starts with $1 for each block of
# config-updater, as block and line in turn. Nonzero when the log is unreadable.
warp_rollout_config_lines() {
    local answer line
    local -A found
    local -a match mbegin mend
    reply=()
    answer=$(warpctl logs "$BUILD_ENV" config-updater "--query=$1" "--since=$ROLLOUT_CONFIG_LOOKBACK" 2>/dev/null) || return 1
    for line in "${(@f)answer}"; do
        if [[ "$line" =~ '\[config-updater\]\[([^]]+)\]' ]]; then
            found[$match[1]]="$1${line#*"$1"}"
        fi
    done
    reply=("${(@kv)found}")
}

# Wait until each host has the release's config, for at most
# ROLLOUT_CONFIG_CAP_SECONDS. A host that is down, or a log that cannot be
# read, holds a release no longer than that: then the rollout goes on with a
# warning that names the hosts. Returns nonzero only when a wait is interrupted.
warp_rollout_config_wait() {
    local label="${BUILD_ENV}: config \`${EXTERNAL_WARP_VERSION}\`"
    local block unread
    local -A complete failed
    local -a missing waiting reply
    local -i started now waited announced=0
    if (( ! ${#ROLLOUT_CONFIG_BLOCKS} )); then
        builder_message "warning: ${label}: warpctl named no host for it, so the rollout goes on without knowing whether the hosts have it"
        return 0
    fi
    started=$(validator_idle_now)
    while true; do
        unread=""
        if warp_rollout_config_lines "Config version ${WARP_VERSION} is complete."; then
            complete=("${(@)reply}")
        else
            unread=yes
        fi
        missing=()
        for block in "${ROLLOUT_CONFIG_BLOCKS[@]}"; do
            (( ${+complete[$block]} )) || missing+=("$block")
        done
        now=$(validator_idle_now)
        waited=$(( now - started ))
        if (( ! ${#missing} )); then
            if (( announced )); then
                builder_message "${label} is on all ${#ROLLOUT_CONFIG_BLOCKS} hosts after $(( (waited + 59) / 60 )) min"
            else
                builder_message "${label} is on all ${#ROLLOUT_CONFIG_BLOCKS} hosts"
            fi
            return 0
        fi
        # an updater that failed ends and is not started again for this version
        waiting=("${missing[@]}")
        if [[ -z "$unread" ]] && warp_rollout_config_lines "Config version ${WARP_VERSION} failed: "; then
            local -A lines=("${(@)reply}")
            waiting=()
            for block in "${missing[@]}"; do
                if (( ! ${+lines[$block]} )); then
                    waiting+=("$block")
                elif (( ! ${+failed[$block]} )); then
                    failed[$block]=yes
                    builder_message "warning: ${label} is not on ${block}: ${lines[$block]}"
                fi
            done
        fi
        if (( ! ${#waiting} || waited >= ROLLOUT_CONFIG_CAP_SECONDS )); then
            builder_message "warning: ${label} is missing on ${(j:, :)missing} after $(( waited / 60 )) min${unread:+ (the hosts' log is unreadable)}. The rollout goes on: a service there starts with the config before it, and restarts once if this one still arrives."
            return 0
        fi
        if (( ! announced )); then
            announced=1
            builder_message "${label}: waiting for ${#waiting} of ${#ROLLOUT_CONFIG_BLOCKS} hosts before the first wave"
        else
            print -r -- "${label}: still waiting ($(( waited / 60 )) min) for ${(j:, :)waiting}"
        fi
        sleep "$ROLLOUT_CONFIG_POLL_SECONDS" || return $?
    done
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
    # Proxy closes every wave (2026-12-09): restarting all of its blocks in
    # one pass made their clients reconnect at once and slowed the api, so a
    # quarter of them restarts per wave, with the wave's sample, stage wait
    # and the next wave's other promotions before the next quarter. Like lb,
    # proxy cannot use --only-older, so each later wave selects the blocks the
    # earlier waves promoted again: that rewrites their deployment selectors
    # to the same version and retags them, and a block's worker restarts it
    # only when its selector's version changes, so each block restarts once.
    staged_services=(mmm lb taskworker api connect web app mcp dns gkm evs sockets tlsedge mxedge mxedge-platform proxy)
    # Gossip has no status route and stays a single pass at 100%. smtpedge,
    # host-pinned and unexposed, deploys in one pass too (D-OPS-11), and so does
    # each edge host's dns signer, host-pinned with no lb status route, after it:
    # one host at a time, the edges holding no NS first and each NS edge's once
    # the stop rule holds (owner decision 809; dns_signer_services), so a stop
    # before an NS edge's signer leaves the others deployed.
    single_pass_services=(gossip smtpedge)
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
    # before grafana, whose own restart interrupts the hosts' log
    warp_rollout_config_wait || return $?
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
