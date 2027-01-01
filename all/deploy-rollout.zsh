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
# The release hold (release-hold.zsh, beside this file), read right before each
# promotion, after the gates, which can wait for hours.
source "${${(%):-%x}:A:h}/release-hold.zsh" || return $?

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

# Wait until the validator reads idle before deploying $1 at $2 percent ($3,
# when given, names the step instead, as a connect wave names its block).
# Returns nonzero only when a wait is interrupted.
validator_idle_gate() {
    local service="$1"
    local percent="$2"
    local label="${3:-${BUILD_ENV}[${percent}%] ${service}}"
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
    local label="${3:-${BUILD_ENV}[${percent}%] ${service}}"
    local scope=""
    # the taskworker runs the settlement close
    [[ "$service" = taskworker ]] && scope=close
    while true; do
        validator_idle_gate "$service" "$percent" "$label" || return $?
        epoch_freeze_gate "$label" "$scope" || return $?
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
    dns_rollout_tries dns_rollout_clean "$service"
}

# One reading of the stop rule.
dns_rollout_clean() {
    local service="$1" evidence line
    evidence="$(${(z)DNS_ROLLOUT_CHECK} --service=connect --expected-version="$WARP_VERSION")" || return 1
    printf '%s\n' "$evidence"
    for line in "${(@f)evidence}"; do
        [[ "$line" == "connect serving $WARP_VERSION tcp+udp dns-canary clear" ]] && return 0
    done
    printf '%s waits: no ready connect block at %s and clear canary\n' "$service" "$WARP_VERSION" >&2
    return 1
}

# The first reading, while no block is on the release: connect's whole check.
dns_rollout_canary_check() {
    if [[ -z "${SLO_BURN_CHECK:-}" ]]; then
        warp_rollout_gate connect
        return $?
    fi
    dns_rollout_tries warp_rollout_gate connect
}

# Read "$@" until it succeeds. One reading asks dozens of questions over UDP, and
# one lost packet must not end a release.
DNS_ROLLOUT_TRIES=3
DNS_ROLLOUT_RETRY_SECONDS=60
dns_rollout_tries() {
    local -i try
    for (( try = 1; ; try++ )); do
        "$@" && return 0
        (( try < DNS_ROLLOUT_TRIES )) || return 1
        print -r -- "the DNS stop rule does not read clean (${try} of ${DNS_ROLLOUT_TRIES}); again in ${DNS_ROLLOUT_RETRY_SECONDS} s"
        sleep "$DNS_ROLLOUT_RETRY_SECONDS" || return 1
    done
}

# A deploy returns before its block restarts, so the stop rule read right after
# it reads the process of before. Wait until the last connect block or signer
# has run as long as connect's own waves leave between two blocks.
DNS_ROLLOUT_LAST=0
dns_rollout_settle() {
    local -i wait
    (( DNS_ROLLOUT_LAST > 0 )) || return 0
    (( wait = DNS_ROLLOUT_LAST + CONNECT_WAVE_MIN_SECONDS - $(validator_idle_now) )) || true
    (( wait > 0 )) || return 0
    print -r -- "$1 waits ${wait} s, until the stop rule reads what was deployed last"
    sleep "$wait"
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
# unheld. With signers DNSEDGE_ROLLOUT has to be 0 or 1 (65): a release that is
# run again, or a rollout finished by hand, would otherwise forget the hold. The
# early preflight reads this list too, before anything is built.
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
    if (( ${#signers} )) && [[ "${DNSEDGE_ROLLOUT:-}" != [01] ]]; then
        printf 'the dns signers wait: set DNSEDGE_ROLLOUT=1 if connect serves the zone (sidecar.yml turns dnsedge on), so that the DNS stop rule is read, or DNSEDGE_ROLLOUT=0 if it does not yet\n' >&2
        return 65
    fi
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

# Deploy the signers, in dns_signer_services' order.
warp_rollout_dns_signers() {
    local service
    for service in "$@"; do
        warp_rollout_deploy "$service" 100 || return $?
    done
}

# The signers of a held zone, after connect's own waves. They go only once every
# connect block is on the release: a block and its host's signer are of one
# build, and connect may have held blocks back or left one on a newer build.
warp_rollout_dns_signers_after_connect() {
    local block
    local -a behind
    (( $# )) || return 0
    connect_wave_list || return $?
    for block in "${connect_wave_blocks[@]}"; do
        [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]] || behind+=("$block")
    done
    if (( ${#behind} )); then
        builder_message "warning: ${BUILD_ENV} dns signers stay on their current build, since connect ${(j:, :)behind} is not on ${WARP_VERSION}. They follow connect: in the next release, or with finish-connect-rollout.zsh"
        return 0
    fi
    warp_rollout_dns_signers "$@"
}

# The sidecar's services, whose SLO burn gates every rollout wave they are in
# (D-OPS-9, §19.8; OPS-M3-02). feedback is none of them: §19.8 gives it no SLO,
# so the monitor has nothing to read for it.
sidecar_burn_gated_services=(evs gkm sockets dns tlsedge mxedge mxedge-platform smtpedge compute searchsigner)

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

# The services that an env need not run. searchsigner needs two hosts and a
# database of its own, feedback the support host's name. run.sh builds their
# images with every release, and a release deploys the ones that the env's
# services.yml runs, since warpctl deploy stops on a service with no blocks.
rollout_optional_services=(feedback searchsigner)

# The optional services that services.yml runs, one a line, as `warpctl ls
# config-services` lists them. A list that cannot be read fails closed.
warp_rollout_optional_services() {
    local listed service
    local -a running
    listed="$(warpctl ls config-services "$BUILD_ENV")" || return $?
    running=(${(f)listed})
    for service in "${rollout_optional_services[@]}"; do
        (( ! ${running[(Ie)$service]} )) || printf '%s\n' "$service"
    done
}

# Every promotion except config-updater's waits for the validator-idle gate
# and the epoch freeze (warp_rollout_gates); preflight never does.
warp_rollout_deploy() {
    local service="$1"
    local percent="$2"
    local -a deploy_args
    local success_suffix=""
    local gated=yes
    local stop_rule=""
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
        smtpedge|searchsigner|dnssigner-?*)
            # an NS edge's signer reads the stop rule right before its deploy while
            # the release holds the zone; a preflight checks the class alone
            if [[ "$service" == dnssigner-?* ]] && dns_rollout_holds && dns_ns_signer "$service"; then
                stop_rule=yes
            fi
            deploy_args+=(--initialize-unset)
            success_suffix=" (initialize unset)"
            ;;
        mmm|evs|gkm|sockets|dns|tlsedge|mxedge|mxedge-platform|compute|feedback)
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
        if [[ -n "$stop_rule" ]]; then
            dns_rollout_settle "$service" || return $?
        fi
        warp_rollout_gates "$service" "$percent" || return $?
        # after the gates, which can wait for hours
        if [[ -n "$stop_rule" ]] && ! dns_rollout_stop_check "$service"; then
            builder_message "warning: ${BUILD_ENV} ${service} stays on its current build: the DNS stop rule does not read clean (the build log says why). Nothing is rolled back. $(connect_wave_finish_text)"
            return 65
        fi
    fi

    if [[ "${3:-}" != preflight ]]; then
        release_hold_check "${BUILD_ENV}[${percent}%] ${service}" || return $?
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
    case "$service" in
        connect|dnssigner-?*) DNS_ROLLOUT_LAST=$(validator_idle_now) ;;
    esac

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

# Connect waves (2026-12-17).
#
# Every nightly rollout made Main's database queue. A connect block runs one
# connect on every edge and holds about a quarter of the clients (beta about
# 1%), and when it restarts its clients reconnect, which opens sessions and
# contracts. The cumulative waves restarted connect's blocks about three
# minutes apart, so their reconnects overlapped: on 2026-12-17 all of
# connect restarted within 15 minutes, its clients fell from 270k to 199k,
# and up to 15% of api requests took over 5 s for 16 minutes, until the last
# old processes drained (on 2026-12-13, 16 minutes at up to 18%). One block
# on its own (2026-12-15) cost about 4 minutes at up to 9%
# (factury postmortem/2026-12-17-rollout-reconnect-waves.md).
#
# So connect leaves the cumulative waves and rolls after them, one block per
# wave, in warpctl's block order (the order --percent takes). Before each
# wave, the first one included:
#   - at least CONNECT_WAVE_MIN_SECONDS since the previous wave (the first
#     wave counts from the other services' last one);
#   - the earlier waves have drained: clients still on an older connect in the
#     blocks already on this release are at most CONNECT_WAVE_DRAINED_PERCENT
#     of all connect clients (connect moves its clients off in about 5
#     minutes, or at its drain's pace, about 11 for a full block; the emptied
#     old process can linger for a while);
#   - Main is healthy over the last 5 minutes: under
#     CONNECT_WAVE_API_SLOW_PERCENT of api requests over 5 s, PgBouncer's
#     waiting clients under CONNECT_WAVE_PGBOUNCER_WAITING on average, and
#     the oldest pending debit under CONNECT_WAVE_DEBIT_OLDEST_SECONDS;
#   - the block's drain would keep the database primary's CPU busy under
#     CONNECT_WAVE_DB_CPU_PEAK (below);
#   - connect on this release needs less than CONNECT_WAVE_CLIENT_CPU_GROWTH
#     times the processor time per client that it needed before (Connect's
#     processor time, below).
#
# The database primary's CPU (2026-12-21). A block's drain moves its clients
# to the other blocks, and each reconnect's admission and contracts write to
# the database. Past about 0.91 busy over 5 minutes the pools queue: of the 15
# blocks restarted from 2026-12-19 to 2026-12-21, the four whose drains took
# the primary to 0.91-0.94 held the api's p95 at 1.7-5 s, for up to six
# minutes, though api latency, PgBouncer and the debits had read healthy just
# before; the other eleven kept it under 1 s. What a drain adds follows how
# fast it moves its clients: about CONNECT_WAVE_DB_CPU_PER_RECONNECT for each
# one a second, so 0.10-0.17 for a full block of about 150k residents moved
# within 4 min 30 s. One of the four started from 0.78, so no limit on the
# primary's present CPU alone both holds such a block and lets a gentler one
# start on a busy night.
#
# So a wave starts only while the primary's CPU over the last 5 minutes plus
# what this block's drain will add is under CONNECT_WAVE_DB_CPU_PEAK. The
# drain runs the code of the build the block runs now, not the release's, so
# its rate is read from the block's running processes: each moves its clients
# within CONNECT_WAVE_DRAIN_SECONDS, however many it holds, but one that
# publishes its drain's pace (urnetwork_connect_drain_migrations_per_second)
# moves no more than that many a second. A full block then starts under about
# 0.76 on a build without a pace and under about 0.84 on one of six processes
# at 40 a second. (A process of a few thousand clients moves them in two
# minutes instead, which for beta's six adds under 0.01.) The primary is the
# host whose Postgres exporter reads pg_replication_is_replica 0, so no host
# is named here.
#
# Connect's processor time (2026-12-28). A release whose connect needs much
# more processor time for the same clients still reads healthy above while few
# blocks run it, and fills the hosts once all do. So each reading compares the
# processor time per connected client, over the last 5 minutes, of the
# promoted blocks' processes on this release with that of the other blocks.
# Blocks differ on one build too, by the clients they happen to hold, but the
# ratio between them holds for hours. So what is expected of the promoted
# blocks is the other blocks' present figure times the ratio between the two
# in the hour before the release first ran. (Per transferred byte the ratio
# holds far less well.) Mimir is asked when that hour was, so
# finish-connect-rollout.zsh compares with the same one. A block with less than
# CONNECT_WAVE_CLIENT_CPU_SHARE_PERCENT of connect's clients is left out: what
# a process needs with no clients weighs too much in it. Until a promoted block
# holds that share there is nothing to compare, and the check passes.
#
# Then come the validator-idle gate and the epoch freeze, as for every
# promotion. The reads come from Mimir through Grafana with the validator
# gate's credential, and a reading that cannot be used waits like a bad one.
# A wave that cannot open within CONNECT_WAVE_CAP_SECONDS, or any wave once the
# connect rollout has run CONNECT_WAVE_BUDGET_SECONDS, holds the remaining
# blocks on their current build and says so. The rollout then ends without
# them: nothing is rolled back, and the next release's rollout promotes them
# (--only-older), unless finish-connect-rollout.zsh does by hand first, one
# block per wave through these checks. (One warpctl deploy naming several
# blocks restarts them all at once.)
#
# The windows (2026-12-22). The primary has room for a full block's drain at
# some hours only. Replayed on 2026-12-15 and 2026-12-19 to 2026-12-21, this
# gate restarted every block on each day when the waves began from 07:00Z to
# 08:15Z or from 20:00Z to 21:30Z, and as few as one of five from 10:00Z to
# 19:00Z. So a nightly starts at any hour, for its other services, and
# connect's waves begin only inside CONNECT_WAVE_WINDOWS. A rollout that comes
# to connect outside them waits for the next one, 11 h 45 min at most, and
# says every 15 minutes what it waits for and until when. Creating the file
# $WARP_HOME/connect-waves-now while it waits begins the waves at once; every
# check above still holds each block. After a wait nothing read before it is
# used.
#
# No wave starts in CONNECT_WAVE_NIGHT, whoever began the waves. At 00:00Z the
# day's data grant writes about 5 million rows in one transaction, 21-22
# minutes long, and must commit before 01:00Z or the networks on the free plan
# have no data; the api is slowest then too. From 01:00Z the night's exports
# read the primary. The clock is read at every check and again right before
# each deploy. The blocks left when the night comes wait for the next window.
CONNECT_WAVE_MIN_SECONDS=600
CONNECT_WAVE_POLL_SECONDS=60
CONNECT_WAVE_CAP_SECONDS=3600
CONNECT_WAVE_BUDGET_SECONDS=10800
CONNECT_WAVE_DRAINED_PERCENT=1
CONNECT_WAVE_API_SLOW_PERCENT=0.5
CONNECT_WAVE_PGBOUNCER_WAITING=200
CONNECT_WAVE_DEBIT_OLDEST_SECONDS=300
CONNECT_WAVE_DB_CPU_PEAK=0.91
CONNECT_WAVE_DB_CPU_PER_RECONNECT=0.00027
CONNECT_WAVE_DRAIN_SECONDS=270
CONNECT_WAVE_CLIENT_CPU_GROWTH=1.25
CONNECT_WAVE_CLIENT_CPU_SHARE_PERCENT=5
# UTC: when connect's waves may begin, each window's first and last minute,
# and the hours no wave starts in, the last minute excepted
typeset -ga CONNECT_WAVE_WINDOWS=(07:00 08:15 20:00 21:30)
typeset -ga CONNECT_WAVE_NIGHT=(23:30 04:50)
CONNECT_WAVE_NIGHT_WHY="no wave starts from 23:30Z to 04:50Z, while the day's data grant and the night's exports use the database primary"
CONNECT_WAVE_REPORT_SECONDS=900
CONNECT_WAVE_WAIT_POLL_SECONDS=60
# Releases before 2026.12.18 keep connect in the cumulative waves: the
# 2026.12.17 release rolls on 2026-12-18, the morning of SN25 epoch 10's
# close, with the rollout it was built with. Remove this after that rollout.
CONNECT_WAVES_FROM=20261218
# connect's blocks in warpctl's order, and the version each is promoted to
typeset -ga connect_wave_blocks
typeset -gA connect_wave_versions
# when the connect rollout and its latest wave started
CONNECT_WAVE_STARTED=0
CONNECT_WAVE_LAST=0
# the last answer's values (connect_wave_read), and each block's processor
# time and clients in the hour before this release first ran
typeset -gA connect_wave_values
typeset -gA connect_wave_before
# set by connect_wave_gate to why the remaining blocks hold, and to yes when
# only the night holds them, so they wait for the next window
connect_wave_night=""
connect_wave_held=""

# Whether this release rolls connect in waves (see CONNECT_WAVES_FROM). A
# version whose date cannot be read does.
connect_waves_apply() {
    local base="${WARP_VERSION%%+*}"
    local -a parts
    parts=("${(@s:.:)base}")
    if (( ${#parts} != 3 )) || [[ ! "${parts[1]}${parts[2]}${parts[3]}" =~ '^[0-9]+$' ]]; then
        return 0
    fi
    (( parts[1] * 10000 + parts[2] * 100 + parts[3] >= CONNECT_WAVES_FROM ))
}

# Hosted proxies by hand, for releases from this date on. A hosted proxy that
# starts again opens all of its exits at once, so a restart is rolled after the
# build, one group at a time and each group watched before the next. The waves
# leave proxy out: its image is built, checked, tagged and published in the
# release's version as every other, and its groups stay on the version they run
# until the hand roll. A wave restarts a quarter of the groups together; proxy
# goes back into the waves, by removing this date, once that has been measured.
PROXY_BY_HAND_FROM=20270101

# Whether this release leaves the hosted proxies to be rolled by hand (see
# PROXY_BY_HAND_FROM). A version without a date rolls them in the waves.
proxy_by_hand_applies() {
    local base="${WARP_VERSION%%+*}"
    local -a parts
    parts=("${(@s:.:)base}")
    if (( ${#parts} != 3 )) || [[ ! "${parts[1]}${parts[2]}${parts[3]}" =~ '^[0-9]+$' ]]; then
        return 1
    fi
    (( parts[1] * 10000 + parts[2] * 100 + parts[3] >= PROXY_BY_HAND_FROM ))
}

# Read connect's blocks, in warpctl's order, and the version each block's
# deployment selector holds, into connect_wave_blocks and
# connect_wave_versions.
connect_wave_list() {
    local listing line
    local code
    listing="$(warpctl ls versions "$BUILD_ENV" connect)"
    code=$?
    if (( code != 0 )); then
        return "$code"
    fi
    connect_wave_blocks=()
    connect_wave_versions=()
    for line in "${(@f)listing}"; do
        if [[ "$line" =~ '^\[connect\]\[([A-Za-z0-9_-]+)\] ([^ ]+)$' ]]; then
            connect_wave_blocks+=("${match[1]}")
            connect_wave_versions[${match[1]}]="${match[2]}"
        fi
    done
    if (( ${#connect_wave_blocks} == 0 )); then
        builder_message "error: ${BUILD_ENV} connect: warpctl lists no connect blocks"
        return 65
    fi
}

# REPLY: the blocks already on this release, as a Prometheus alternation.
connect_wave_promoted() {
    local block
    local -a promoted
    for block in "${connect_wave_blocks[@]}"; do
        [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]] && promoted+=("$block")
    done
    REPLY="${(j:|:)promoted}"
}

# REPLY: the clients a second that restarting block $1 moves to the other
# blocks, as a Prometheus expression: the sum over the block's running
# processes of what each one's drain moves (see The database primary's CPU). A
# process's clients are its residents, the ones its drain moves. A block that
# reports no residents has no value, and the reading waits.
connect_wave_reconnects() {
    local series="{env=\"${BUILD_ENV}\",job=\"connect\",block=\"$1\"}"
    local residents="sum by (host, block, instance) (urnetwork_connect_resident_clients${series})"
    local pace="(max by (host, block, instance) (urnetwork_connect_drain_migrations_per_second${series}) > 0)"
    local rate="${residents} / ${CONNECT_WAVE_DRAIN_SECONDS}"
    # the lesser of the two for a process with a pace, then the rate alone for
    # the others
    REPLY="sum((${rate} < ${pace}) or (${pace} and ${residents}) or (${rate}))"
}

# The one query a reading makes before block $2's wave, with the blocks in the
# alternation $1 promoted: each check is a series labeled by its name.
connect_wave_query() {
    local promoted="$1"
    connect_wave_reconnects "$2"
    local reconnects="$REPLY"
    local env="env=\"${BUILD_ENV}\""
    local cpu="rate(process_cpu_seconds_total{${env},job=\"connect\"}[5m])"
    local clients="avg_over_time(urnetwork_connect_connected_clients{${env},job=\"connect\"}[5m])"
    local release="on (host, block, instance) urnetwork_build_info{${env},service=\"connect\",version=\"${WARP_VERSION}\"}"
    print -r -- "label_replace(100 * (1 - sum(rate(urnetwork_http_request_duration_seconds_bucket{${env},job=\"api\",le=\"5\"}[5m])) / sum(rate(urnetwork_http_request_duration_seconds_count{${env},job=\"api\"}[5m]))), \"check\", \"api_slow_percent\", \"\", \"\") or label_replace(avg_over_time(sum(pgbouncer_pool_clients_waiting{${env}})[5m:15s]), \"check\", \"pgbouncer_waiting\", \"\", \"\") or label_replace(max(urnetwork_transfer_debit_oldest_seconds{${env},state=\"pending\"}), \"check\", \"debit_oldest_seconds\", \"\", \"\") or label_replace(1 - avg(rate(node_cpu_seconds_total{${env},job=\"node\",mode=\"idle\"}[5m]) and on (host) (pg_replication_is_replica{${env},job=\"postgres\"} == 0)), \"check\", \"db_cpu\", \"\", \"\") or label_replace(${reconnects}, \"check\", \"reconnects\", \"\", \"\") or label_replace(sum(urnetwork_connect_connected_clients{${env},job=\"connect\"}), \"check\", \"connect_clients\", \"\", \"\") or label_replace(sum(urnetwork_connect_connected_clients{${env},job=\"connect\"} and on (host, block, instance) urnetwork_build_info{${env},service=\"connect\",block=~\"${promoted}\",version!=\"${WARP_VERSION}\"}) or vector(0), \"check\", \"old_clients\", \"\", \"\") or label_replace(sum by (block) (${cpu} and ${release}), \"check\", \"release_cpu\", \"\", \"\") or label_replace(sum by (block) (${clients} and ${release}), \"check\", \"release_clients\", \"\", \"\") or label_replace(sum by (block) (${cpu} unless ${release}), \"check\", \"other_cpu\", \"\", \"\") or label_replace(sum by (block) (${clients} unless ${release}), \"check\", \"other_clients\", \"\", \"\")"
}

# Whether $1 is a number as Prometheus prints one; NaN and infinities are not.
connect_wave_number() {
    [[ "$1" =~ '^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$' ]]
}

# Ask Mimir $1 and set connect_wave_values to the answer: each series' value
# under its check, or under check:block for a series of one block. Returns
# nonzero, with connect_wave_reason set, when there is no answer.
connect_wave_read() {
    local answer lines line
    local -a fields
    local -i code
    connect_wave_values=()
    answer=$(validator_idle_prometheus "$1")
    code=$?
    if (( code == 64 )); then
        connect_wave_reason="Main's health is unreadable: the Grafana admin credential is unreadable"
        return 1
    elif (( code != 0 )); then
        connect_wave_reason="Main's health is unreadable (Grafana curl exit $code)"
        return 1
    fi
    lines=$(print -r -- "$answer" | jq -r 'if .status == "success" then .data.result[] | [(.metric.check // "") + (if .metric.block then ":" + .metric.block else "" end), (.value[1] // "")] | @tsv else error("query failed") end' 2>/dev/null)
    if (( $? != 0 )); then
        connect_wave_reason="Main's health is unreadable (not a Prometheus answer)"
        return 1
    fi
    for line in "${(@f)lines}"; do
        [[ -n "$line" ]] || continue
        fields=("${(@ps:\t:)line}")
        [[ -n "${fields[1]:-}" ]] || continue
        connect_wave_values[${fields[1]}]="${fields[2]:-}"
    done
}

# Read each block's processor time and clients in the hour before this release
# first ran a connect process, into connect_wave_before. The hour ends 10
# minutes before the first sample found at 5-minute steps, so no process of
# the release is in it. Read once: it does not change. Returns nonzero, with
# connect_wave_reason set, when it cannot be used.
connect_wave_before_read() {
    (( ${#connect_wave_before} )) && return 0
    local env="env=\"${BUILD_ENV}\""
    local seen
    local -i at
    connect_wave_read "label_replace(min(min_over_time(timestamp(urnetwork_build_info{${env},service=\"connect\",version=\"${WARP_VERSION}\"})[7d:5m])), \"check\", \"release_seen\", \"\", \"\")" || return 1
    seen="${connect_wave_values[release_seen]:-}"
    if ! connect_wave_number "$seen"; then
        connect_wave_reason="Main's health is unreadable (no usable release_seen)"
        return 1
    fi
    at=$(( seen - 600 ))
    connect_wave_read "label_replace(sum by (block) (rate(process_cpu_seconds_total{${env},job=\"connect\"}[1h] @ ${at})), \"check\", \"cpu\", \"\", \"\") or label_replace(sum by (block) (avg_over_time(urnetwork_connect_connected_clients{${env},job=\"connect\"}[1h] @ ${at})), \"check\", \"clients\", \"\", \"\")" || return 1
    if (( ${#connect_wave_values} == 0 )); then
        connect_wave_reason="Main's health is unreadable (no connect processor time from before this release)"
        return 1
    fi
    connect_wave_before=("${(@kv)connect_wave_values}")
}

# Compare the processor time per client of the promoted blocks with that of
# the others (Connect's processor time, above), from the reading in
# connect_wave_values. On success reply=(present expected), in seconds a
# second for each client, or () when there is nothing to compare yet. Returns
# nonzero, with connect_wave_reason set, when a figure cannot be used.
connect_wave_client_cpu() {
    local block side kind name least expected
    local -a compared
    local -A now sides sums
    now=("${(@kv)connect_wave_values}")
    least=$(( now[connect_clients] * CONNECT_WAVE_CLIENT_CPU_SHARE_PERCENT / 100.0 ))
    reply=()
    for block in "${connect_wave_blocks[@]}"; do
        side=other
        [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]] && side=release
        name="${side}_clients:${block}"
        if ! connect_wave_number "${now[$name]:-}"; then
            # a promoted block reports by now; another one may hold no clients
            [[ "$side" = other ]] && continue
            connect_wave_reason="Main's health is unreadable (no usable ${name})"
            return 1
        fi
        (( now[$name] >= least )) || continue
        name="${side}_cpu:${block}"
        if ! connect_wave_number "${now[$name]:-}"; then
            connect_wave_reason="Main's health is unreadable (no usable ${name})"
            return 1
        fi
        compared+=("${side}:${block}")
        sides[$side]=yes
    done
    (( ${#sides} == 2 )) || return 0
    connect_wave_before_read || return 1
    for name in "${compared[@]}"; do
        side="${name%%:*}"
        block="${name#*:}"
        # a block that had no clients then, a new one, has no ratio to keep
        connect_wave_number "${connect_wave_before[cpu:${block}]:-}" &&
            connect_wave_number "${connect_wave_before[clients:${block}]:-}" &&
            (( connect_wave_before[clients:${block}] > 0 && connect_wave_before[cpu:${block}] > 0 )) || continue
        for kind in cpu clients; do
            sums[${side}_${kind}]=$(( ${sums[${side}_${kind}]:-0.0} + now[${side}_${kind}:${block}] ))
            sums[${side}_${kind}_before]=$(( ${sums[${side}_${kind}_before]:-0.0} + connect_wave_before[${kind}:${block}] ))
        done
    done
    [[ -n "${sums[release_clients]:-}" && -n "${sums[other_clients]:-}" ]] || return 0
    expected=$(( (sums[other_cpu] / sums[other_clients]) * (sums[release_cpu_before] / sums[release_clients_before]) / (sums[other_cpu_before] / sums[other_clients_before]) ))
    if (( expected <= 0 )); then
        connect_wave_reason="Main's health is unreadable (no processor time of the blocks on other builds)"
        return 1
    fi
    reply=($(( sums[release_cpu] / sums[release_clients] )) "$expected")
}

# One reading before block $2's wave at unix time $1. Sets connect_wave_state
# (open, wait), connect_wave_reason, and connect_wave_signal: window while
# the previous wave's minimum time runs, health once Main was read.
connect_wave_check() {
    local -i now="$1"
    local block="$2"
    local -i since=$(( now - CONNECT_WAVE_LAST ))
    local name
    local -a waits reply
    local -A values
    local api pgbouncer debit dbcpu reconnects dbcpu_peak clients old growth=0 reading
    connect_wave_state=wait
    connect_wave_signal=window
    if (( since < CONNECT_WAVE_MIN_SECONDS )); then
        connect_wave_reason="$(( since / 60 )) min since the previous wave; each wave gets $(( CONNECT_WAVE_MIN_SECONDS / 60 )) min"
        return 0
    fi
    connect_wave_signal=health
    connect_wave_promoted
    connect_wave_read "$(connect_wave_query "$REPLY" "$block")" || return 0
    values=("${(@kv)connect_wave_values}")
    for name in api_slow_percent pgbouncer_waiting debit_oldest_seconds db_cpu reconnects connect_clients old_clients; do
        if ! connect_wave_number "${values[$name]:-}"; then
            connect_wave_reason="Main's health is unreadable (no usable ${name})"
            return 0
        fi
    done
    api="${values[api_slow_percent]}"
    pgbouncer="${values[pgbouncer_waiting]}"
    debit="${values[debit_oldest_seconds]}"
    dbcpu="${values[db_cpu]}"
    reconnects="${values[reconnects]}"
    dbcpu_peak=$(( dbcpu + reconnects * CONNECT_WAVE_DB_CPU_PER_RECONNECT ))
    clients="${values[connect_clients]}"
    old="${values[old_clients]}"
    if (( clients <= 0 )); then
        connect_wave_reason="Main's health is unreadable (no connect clients reported)"
        return 0
    fi
    connect_wave_client_cpu || return 0
    reading="api over 5 s $(printf '%.2f' "$api")%, PgBouncer waiting $(printf '%.0f' "$pgbouncer"), oldest debit $(printf '%.0f' "$debit") s, database primary CPU $(printf '%.2f' "$dbcpu") and $(printf '%.2f' "$dbcpu_peak") with this block's $(printf '%.0f' "$reconnects") reconnects a second, $(printf '%.0f' "$old") of $(printf '%.0f' "$clients") connect clients ($(printf '%.1f' $(( old * 100.0 / clients )))%) still on older processes of the promoted blocks"
    if (( ${#reply} )); then
        growth=$(( reply[1] / reply[2] ))
        reading+=", connect's processor time per client $(printf '%.3f' $(( reply[1] * 1000 ))) ms a second on this release, $(printf '%.3f' $(( reply[2] * 1000 ))) expected from the other blocks ($(printf '%.2f' "$growth") times)"
    fi
    (( old * 100.0 <= CONNECT_WAVE_DRAINED_PERCENT * clients )) || waits+=("the previous wave has not drained")
    (( api < CONNECT_WAVE_API_SLOW_PERCENT )) || waits+=("api requests over 5 s at or above ${CONNECT_WAVE_API_SLOW_PERCENT}%")
    (( pgbouncer < CONNECT_WAVE_PGBOUNCER_WAITING )) || waits+=("PgBouncer waiting at or above ${CONNECT_WAVE_PGBOUNCER_WAITING}")
    (( debit < CONNECT_WAVE_DEBIT_OLDEST_SECONDS )) || waits+=("oldest debit at or above ${CONNECT_WAVE_DEBIT_OLDEST_SECONDS} s")
    (( dbcpu_peak < CONNECT_WAVE_DB_CPU_PEAK )) || waits+=("database primary CPU at or above ${CONNECT_WAVE_DB_CPU_PEAK} once this block drains")
    # while a wave drains, its clients' reconnects are in the figure
    (( growth < CONNECT_WAVE_CLIENT_CPU_GROWTH || old * 100.0 > CONNECT_WAVE_DRAINED_PERCENT * clients )) || waits+=("connect's processor time per client at or above ${CONNECT_WAVE_CLIENT_CPU_GROWTH} times what the other blocks lead to expect")
    if (( ${#waits} )); then
        connect_wave_reason="${(j:; :)waits} (${reading})"
        return 0
    fi
    connect_wave_state=open
    connect_wave_reason="$reading"
}

# Wait for block $2's connect wave, labeled $1; $3 set when this reads again
# after a validator or freeze wait. Sets connect_wave_held to why the
# remaining blocks hold, or empty to go on. Returns nonzero only when a wait is
# interrupted.
connect_wave_gate() {
    local label="$1"
    local block="$2"
    local again="${3:-}"
    local -i started now waited announced=0 remaining
    connect_wave_held=""
    connect_wave_night=""
    started=$(validator_idle_now)
    while true; do
        now=$(validator_idle_now)
        waited=$(( now - started ))
        if connect_wave_night_ends "$now"; then
            connect_wave_night=yes
            connect_wave_held="$CONNECT_WAVE_NIGHT_WHY"
            return 0
        fi
        if (( now - CONNECT_WAVE_STARTED >= CONNECT_WAVE_BUDGET_SECONDS )); then
            connect_wave_held="the connect rollout has run $(( (now - CONNECT_WAVE_STARTED) / 60 )) min, past its $(( CONNECT_WAVE_BUDGET_SECONDS / 60 )) min budget"
            return 0
        fi
        connect_wave_check "$now" "$block"
        if [[ "$connect_wave_state" = open ]]; then
            if [[ -n "$again" ]]; then
                print -r -- "${label}: Main still healthy: ${connect_wave_reason}"
            else
                builder_message "${label}: wave opens after $(( (waited + 59) / 60 )) min: ${connect_wave_reason}"
            fi
            return 0
        fi
        if (( waited >= CONNECT_WAVE_CAP_SECONDS )); then
            connect_wave_held="the wave waited $(( waited / 60 )) min: ${connect_wave_reason}"
            return 0
        fi
        if [[ "$connect_wave_signal" = window ]]; then
            # nothing to read until the wave's minimum time has run
            remaining=$(( CONNECT_WAVE_LAST + CONNECT_WAVE_MIN_SECONDS - now ))
            print -r -- "${label}: waiting: ${connect_wave_reason}"
            sleep "$remaining" || return $?
            continue
        fi
        if (( ! announced )); then
            announced=1
            builder_message "${label}: waiting: ${connect_wave_reason}"
        else
            print -r -- "${label}: still waiting ($(( waited / 60 )) min): ${connect_wave_reason}"
        fi
        sleep "$CONNECT_WAVE_POLL_SECONDS" || return $?
    done
}

# REPLY: the first time at or after unix time $1 that the UTC clock reads $2
# (HH:MM).
connect_wave_next() {
    local -i at=$(( $1 - $1 % 86400 + 10#${2%:*} * 3600 + 10#${2#*:} * 60 ))
    (( at >= $1 )) || at+=86400
    REPLY=$at
}

# reply: the first and last minute of the window unix time $1 is in, or of the
# next one, and the unix time it opens, no later than $1 when inside.
connect_wave_next_window() {
    local -i now="$1" index opens latest best=0
    reply=()
    for (( index = 1; index < ${#CONNECT_WAVE_WINDOWS}; index += 2 )); do
        connect_wave_next "$now" "${CONNECT_WAVE_WINDOWS[index+1]}"
        latest=$REPLY
        # the opening before that last minute
        connect_wave_next $(( latest - 86399 )) "${CONNECT_WAVE_WINDOWS[index]}"
        opens=$REPLY
        if (( best == 0 || opens < best )); then
            best=$opens
            reply=("${CONNECT_WAVE_WINDOWS[index]}Z" "${CONNECT_WAVE_WINDOWS[index+1]}Z" "$opens")
        fi
    done
}

# Wait until unix time $1, $2 on the clock, for $3: said at the start and
# every CONNECT_WAVE_REPORT_SECONDS, so a wait never looks like a stuck build.
# A file $4 created meanwhile ends the wait; $4 empty, nothing does.
connect_wave_wait() {
    local -i opens="$1" now left printed
    local clock="$2" what="$3" skip="$4"
    local label="${BUILD_ENV} connect"
    local how="Nothing ends this wait early."
    [[ -n "$skip" ]] && how="To start them now, with every other check kept, run on the builder: touch ${(q)skip}"
    now=$(validator_idle_now)
    left=$(( opens - now ))
    builder_message "${label}: waiting until ${clock}, $(( left / 3600 )) h $(( left % 3600 / 60 )) min from now: ${what}. Every other service is deployed. ${how}"
    printed=$now
    while (( now < opens )); do
        if [[ -n "$skip" && -e "$skip" ]]; then
            rm -f -- "$skip"
            builder_message "${label}: the wait until ${clock} ends now: ${skip} was created"
            return 0
        fi
        left=$(( opens - now ))
        if (( now - printed >= CONNECT_WAVE_REPORT_SECONDS )); then
            printed=$now
            print -r -- "${label}: not stuck, still waiting until ${clock}, $(( left / 3600 )) h $(( left % 3600 / 60 )) min from now: ${what}. ${how}"
        fi
        sleep $(( left < CONNECT_WAVE_WAIT_POLL_SECONDS ? left : CONNECT_WAVE_WAIT_POLL_SECONDS )) || return $?
        now=$(validator_idle_now)
    done
    builder_message "${label}: it is ${clock}; the waves begin"
}

# Wait for the hours connect's waves may begin in (The windows).
connect_wave_window() {
    local skip="${WARP_HOME}/connect-waves-now"
    local -i now
    now=$(validator_idle_now)
    connect_wave_next_window "$now"
    if (( now >= reply[3] )); then
        print -r -- "${BUILD_ENV} connect: inside the waves' window, ${reply[1]} to ${reply[2]}"
        return 0
    fi
    # only a request made while this rollout waits counts
    if [[ -e "$skip" ]]; then
        rm -f -- "$skip"
        builder_message "${BUILD_ENV} connect: ignored and removed ${skip}, which was there before the wait"
    fi
    connect_wave_wait "${reply[3]}" "${reply[1]}" "connect's waves begin only from ${reply[1]} to ${reply[2]}, when the database primary has room for them" "$skip"
}

# True while unix time $1 is in the night (CONNECT_WAVE_NIGHT). REPLY: the
# unix time that night ends.
connect_wave_night_ends() {
    local -i now="$1" ends
    connect_wave_next "$(( now + 1 ))" "${CONNECT_WAVE_NIGHT[2]}"
    ends=$REPLY
    # in the night when it ends before it next begins
    connect_wave_next "$(( now + 1 ))" "${CONNECT_WAVE_NIGHT[1]}"
    local -i begins=$REPLY
    REPLY=$ends
    (( ends < begins ))
}

# Wait until connect's waves may begin: for a window, unless $1 is now, and,
# as a request to begin at once can come at night, for the night's end. The
# budget starts after it, with nothing read before the wait.
connect_wave_begin() {
    local when="$1"
    local -i came
    came=$(validator_idle_now)
    if [[ "$when" != now ]]; then
        connect_wave_window || return $?
    fi
    if connect_wave_night_ends "$(validator_idle_now)"; then
        connect_wave_wait "$REPLY" "${CONNECT_WAVE_NIGHT[2]}Z" "$CONNECT_WAVE_NIGHT_WHY" "" || return $?
    fi
    CONNECT_WAVE_STARTED=$(validator_idle_now)
    if (( CONNECT_WAVE_STARTED > came )); then
        connect_wave_forget
        connect_wave_list || return $?
    fi
}

# Forget what the gates learned before a wait of hours: the validator-idle
# gate that gave up, or found its gauges unusable, starts over. The epoch
# freeze and Main's health keep nothing from one reading to the next.
connect_wave_forget() {
    VALIDATOR_IDLE_GAVE_UP=""
    VALIDATOR_IDLE_UNUSABLE_SINCE=""
    VALIDATOR_IDLE_REPORTED=""
    VALIDATOR_IDLE_TIMING_ONLY=""
}

# Say that blocks $@ stay on their current build, why (connect_wave_held), and
# what finishes them. The command names no block: finish-connect-rollout.zsh
# takes the held ones itself, one per wave, where one warpctl deploy naming
# them would restart them all at once.
connect_wave_hold() {
    builder_message "warning: ${BUILD_ENV} connect holds ${(j:, :)@} on their current build: ${connect_wave_held}. Nothing is rolled back. $(connect_wave_finish_text)"
}

# What finishes the rollout. While the release holds the zone it needs the
# release's own settings, which are named here without their values.
connect_wave_finish_text() {
    local settings=""
    if dns_rollout_holds; then
        settings=", and with DNSEDGE_ROLLOUT=1 and this release's DNS_NS_SIGNERS, DNS_ROLLOUT_CHECK and SLO_BURN_CHECK set"
    fi
    print -r -- "The next release's rollout goes on with it, or by hand on the builder, one block per wave with the same checks${settings}: zsh -l ${(q)BUILD_HOME}/all/finish-connect-rollout.zsh ${WARP_VERSION}"
}

# Q-OPS-5's stop rule right before a block restarts, while the release holds
# the zone (owner decision 810; QD-1458's twelfth answer): the canary alone,
# connect's whole check, while no block is on the release, and from then on the
# release's blocks serving clean.
connect_wave_stop_rule() {
    local -a versions
    dns_rollout_holds || return 0
    versions=("${(@v)connect_wave_versions}")
    if (( ${versions[(Ie)$WARP_VERSION]} )); then
        dns_rollout_stop_check connect && return 0
    else
        dns_rollout_canary_check && return 0
    fi
    printf 'connect stops before %s\n' "$1" >&2
    return 65
}

# Roll connect one block per wave, after the other services (see above). With
# $1 now (finish-connect-rollout.zsh) the waves do not wait for a window.
warp_rollout_connect() {
    local when="${1:-}"
    local block label
    local -a remaining
    local -i index count waves=0 gate_started
    CONNECT_WAVE_LAST=$(validator_idle_now)
    connect_wave_list || return $?
    for block in "${connect_wave_blocks[@]}"; do
        [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]] || remaining+=("$block")
    done
    CONNECT_WAVE_STARTED=$CONNECT_WAVE_LAST
    if (( ${#remaining} > 0 )); then
        connect_wave_begin "$when" || return $?
    fi
    count=${#connect_wave_blocks}
    for (( index = 1; index <= count; index++ )); do
        block="${connect_wave_blocks[index]}"
        if [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]]; then
            print -r -- "${BUILD_ENV}[${block}] connect is already on ${WARP_VERSION}"
            continue
        fi
        label="${BUILD_ENV}[${block}] connect"
        connect_wave_gate "$label" "$block" || return $?
        while [[ -z "$connect_wave_held" ]]; do
            gate_started=$(validator_idle_now)
            warp_rollout_gates connect "$block" "$label" || return $?
            # the gates opened at once, or a validator or freeze wait may
            # have outlasted the reading, so Main is read again; and the
            # night may have come since that reading
            (( $(validator_idle_now) - gate_started < 2 * CONNECT_WAVE_POLL_SECONDS )) &&
                ! connect_wave_night_ends "$(validator_idle_now)" && break
            connect_wave_gate "$label" "$block" again || return $?
        done
        if [[ -n "$connect_wave_held" ]]; then
            remaining=()
            for block in "${(@)connect_wave_blocks[index,-1]}"; do
                [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]] || remaining+=("$block")
            done
            if [[ -n "$connect_wave_night" ]]; then
                builder_message "${BUILD_ENV} connect: ${(j:, :)remaining} wait for the night to pass: ${connect_wave_held}"
                connect_wave_begin "$when" || return $?
                # the same block again, as the list now reads
                (( index -= 1 ))
                continue
            fi
            connect_wave_hold "${remaining[@]}"
            return 0
        fi
        if ! connect_wave_stop_rule "$block"; then
            remaining=()
            for block in "${(@)connect_wave_blocks[index,-1]}"; do
                [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]] || remaining+=("$block")
            done
            connect_wave_held="the DNS stop rule does not read clean (the build log says why)"
            connect_wave_hold "${remaining[@]}"
            return 65
        fi
        release_hold_check "$label" || return $?
        warpctl deploy "$BUILD_ENV" connect "$WARP_VERSION" "$block" --timeout 0 --only-older || return $?
        DNS_ROLLOUT_LAST=$(validator_idle_now)
        builder_message "${label} \`${EXTERNAL_WARP_VERSION}\` deployed (only older)"
        connect_wave_list || return $?
        if [[ "${connect_wave_versions[$block]}" = "$WARP_VERSION" ]]; then
            CONNECT_WAVE_LAST=$(validator_idle_now)
            (( waves += 1 ))
        else
            # --only-older left a block on a newer build: no wave to wait for
            print -r -- "${label} stays on ${connect_wave_versions[$block]}"
        fi
    done
    builder_message "${BUILD_ENV} connect: ${waves} of ${count} blocks restarted, one per wave, in $(( ($(validator_idle_now) - CONNECT_WAVE_STARTED + 59) / 60 )) min"
}

# Roll out services in cumulative waves, stopping at the first failed mutation,
# status boundary, success message, or stage wait; then connect, one block per
# wave (above).
warp_rollout() {
    local -a staged_services
    local -a single_pass_services
    local -a first_pass_services
    local percent
    local service
    local connect_waves=""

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
    # mxedge's platform listener staged after the router (QD-243), then compute,
    # the broker, and feedback where services.yml runs it.
    # Proxy closes every wave (2026-12-09): restarting all of its blocks in
    # one pass made their clients reconnect at once and slowed the api, so a
    # quarter of them restarts per wave, with the wave's sample, stage wait
    # and the next wave's other promotions before the next quarter. Like lb,
    # proxy cannot use --only-older, so each later wave selects the blocks the
    # earlier waves promoted again: that rewrites their deployment selectors
    # to the same version and retags them, and a block's worker restarts it
    # only when its selector's version changes, so each block restarts once.
    local optional_service_list
    local -a optional_services feedback searchsigner
    # read before anything deploys, as the signers are below
    optional_service_list="$(warp_rollout_optional_services)" || return $?
    optional_services=(${(f)optional_service_list})
    feedback=(${(M)optional_services:#feedback})
    searchsigner=(${(M)optional_services:#searchsigner})
    staged_services=(mmm lb taskworker api connect web app mcp dns gkm evs sockets tlsedge mxedge mxedge-platform compute "${feedback[@]}" proxy)
    # Connect rolls after the waves, one block per wave (Connect waves above).
    if connect_waves_apply; then
        connect_waves=yes
        staged_services=("${(@)staged_services:#connect}")
    fi
    if proxy_by_hand_applies; then
        staged_services=("${(@)staged_services:#proxy}")
        builder_message "$BUILD_ENV proxy: left out on purpose, its groups stay on the version they run; it is rolled by hand after this release, one group at a time"
    fi
    # Gossip has no status route and stays a single pass at 100%. smtpedge,
    # host-pinned and unexposed, deploys in one pass too (D-OPS-11), and so does
    # each edge host's dns signer, host-pinned with no lb status route, after it:
    # one host at a time, the edges holding no NS first and each NS edge's once
    # the stop rule holds (owner decision 809; dns_signer_services), so a stop
    # before an NS edge's signer leaves the others deployed.
    single_pass_services=(gossip smtpedge)
    # The search signer, on two hosts of its own with no lb front, deploys in
    # one pass too, where services.yml runs it, but at the head of the first
    # wave: compute's broker asks it to sign for each web search, so no compute
    # block runs a release whose signer is still an older one's.
    first_pass_services=("${searchsigner[@]}")
    local -a dns_signers
    local dns_signer_order
    # read before anything deploys, so a signer list that cannot be read or
    # trusted stops the release at its start
    dns_signer_order="$(dns_signer_services)" || return $?
    dns_signers=(${(f)dns_signer_order})

    warp_rollout_sample 0 || return $?
    for service in "${rollout_optional_services[@]}"; do
        (( ${optional_services[(Ie)$service]} )) ||
            builder_message "${BUILD_ENV} ${service} is not deployed: services.yml does not run it. Its image is \`${EXTERNAL_WARP_VERSION}\`"
    done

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
        # it stand. The first wave also deploys the first pass and the last
        # wave the single pass, so each reads that pass's sidecar services with
        # the staged ones.
        local -a wave_services
        wave_services=("${staged_services[@]}")
        if (( percent == 25 )); then
            wave_services+=("${first_pass_services[@]}")
        fi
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
        # Connect's own waves read it block by block (warp_rollout_connect).
        if [[ -z "$connect_waves" ]] && dns_rollout_holds; then
            if (( percent == 25 )); then
                if ! dns_rollout_canary_check; then
                    printf 'the %s%% wave stops: connect\n' "$percent" >&2
                    return 65
                fi
            elif ! dns_rollout_stop_check connect; then
                printf 'the %s%% wave stops: connect\n' "$percent" >&2
                return 65
            fi
        fi
        if (( percent == 25 )); then
            for service in "${first_pass_services[@]}"; do
                warp_rollout_deploy "$service" 100 || return $?
            done
        fi
        for service in "${staged_services[@]}"; do
            warp_rollout_deploy "$service" "$percent" || return $?
        done

        if (( percent == 100 )); then
            for service in "${single_pass_services[@]}"; do
                warp_rollout_deploy "$service" 100 || return $?
            done
            # an NS edge's signer reads the stop rule on connect's blocks, so
            # with connect's own waves the signers of a held zone follow connect
            if [[ -z "$connect_waves" ]] || ! dns_rollout_holds; then
                warp_rollout_dns_signers "${dns_signers[@]}" || return $?
            fi
        fi

        warp_rollout_sample "$percent" || return $?
        if (( percent < 100 )); then
            sleep "$STAGE_SECONDS" || return $?
        fi
    done

    if [[ -n "$connect_waves" ]]; then
        warp_rollout_connect || return $?
        if dns_rollout_holds; then
            warp_rollout_dns_signers_after_connect "${dns_signers[@]}" || return $?
        fi
    fi
}
