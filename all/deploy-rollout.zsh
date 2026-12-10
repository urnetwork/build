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

# Image digests.
#
# Hosts run a service only at the image digest its deployment record pins,
# never by tag, and warpctl deploy refuses to deploy without one
# (warp/warpctl/IMAGE-DIGESTS.md). The digest of record is the builder's own:
# right after publishing each image, the release stores the image index the
# registry then served, byte for byte, as its private receipt
# (release_image_receipt in release-checkpoints.zsh, which also refuses a later
# read that differs). The image's digest is the SHA-256 of that receipt.
#
# REPLY: the digest of this release's image of service $1. A missing or empty
# receipt refuses the deploy (65): a rollout never deploys an image whose
# digest the release did not record.
release_image_digest() {
    local receipt="${WARP_HOME:-}/.release-checkpoints/${EXTERNAL_WARP_VERSION:-}/image-$1.json"
    local sum
    if [[ -z "${WARP_HOME:-}" || -z "${EXTERNAL_WARP_VERSION:-}" || ! -s "$receipt" ]]; then
        print -u2 -r -- "No image receipt for $1 ${EXTERNAL_WARP_VERSION:-}: refusing to deploy an image whose digest this release did not record ($receipt)"
        return 65
    fi
    sum=$(shasum -a 256 < "$receipt") || return 65
    sum="${sum%% *}"
    if [[ ! "$sum" =~ '^[0-9a-f]{64}$' ]]; then
        print -u2 -r -- "Cannot hash the image receipt for $1 ($receipt)"
        return 65
    fi
    REPLY="sha256:$sum"
}

# Signed pins (warp/warpctl/IMAGE-DIGESTS.md): a host runs a pin only when a
# key built into warpctl signed it. The release signs each image's pin, the
# line `warpctl image-pin` prints for the env, service, version and digest,
# with the build machine's chip key (the key of BUILDER-SHA256SUMS, no
# confirm), once, and keeps the signature file beside the image's receipt.
#
# REPLY: the path of the signature file of this release's pin of service $1
# at digest $2. A missing chip tool or key, or a chip that does not sign,
# refuses the deploy (65).
release_image_pin_signatures() {
    local service="$1" digest="$2"
    local dir="${WARP_HOME:-}/.release-checkpoints/${EXTERNAL_WARP_VERSION:-}"
    local sigs="$dir/image-$service.pin.sigs" statement signature fresh
    local -i code
    if [[ -s "$sigs" ]]; then
        REPLY="$sigs"
        return 0
    fi
    if [[ -z "${BUILD_CHIPSIGN:-}" || -z "${BUILD_CHIP_KEY:-}" || -z "${BUILD_CHIP_KEY_ID:-}" ]]; then
        print -u2 -r -- "Cannot sign the image pin of $service: BUILD_CHIPSIGN, BUILD_CHIP_KEY and BUILD_CHIP_KEY_ID are not set (xops builder/build.sh sets them)"
        return 65
    fi
    statement=$(mktemp "$dir/.image-$service.pin.XXXXXXXX") || return 65
    if ! warpctl image-pin "$BUILD_ENV" "$service" "$WARP_VERSION" "$digest" > "$statement"; then
        rm -f "$statement"
        print -u2 -r -- "Cannot state the image pin of $service $WARP_VERSION at $digest"
        return 65
    fi
    signature=$("$BUILD_CHIPSIGN" sign --key "$BUILD_CHIP_KEY" --key-id "$BUILD_CHIP_KEY_ID" \
        --reason "Pin $service $EXTERNAL_WARP_VERSION" < "$statement")
    code=$?
    rm -f "$statement"
    # an ML-DSA-87 signature is 4627 bytes: 6172 characters of base64
    if (( code != 0 )) || [[ ${#signature} -ne 6172 || "$signature" == *[!A-Za-z0-9+/=]* ]]; then
        print -u2 -r -- "The build machine's chip did not sign the image pin of $service $EXTERNAL_WARP_VERSION"
        return 65
    fi
    fresh=$(mktemp "$dir/.image-$service.pin.sigs.XXXXXXXX") || return 65
    if ! { print -r -- "urnetwork-signatures 1" && print -r -- "ml-dsa-87 $BUILD_CHIP_KEY_ID $signature"; } > "$fresh" ||
       ! mv -f "$fresh" "$sigs"; then
        rm -f "$fresh"
        print -u2 -r -- "Cannot write the signature file of the image pin of $service ($sigs)"
        return 65
    fi
    REPLY="$sigs"
}

# Promote one rollout step without waiting for version convergence, and preserve
# Warpctl's status before reporting success.
# Config-updater, lb, transparent proxy, and statusless Gossip blocks cannot
# observe their live versions through per-block LB status routes, so Warpctl
# deliberately rejects --only-older for those services.
# Every promotion except config-updater's waits for the validator-idle gate
# above; preflight never does.
warp_rollout_deploy() {
    local service="$1"
    local percent="$2"
    local -a deploy_args
    local success_suffix=""
    local gated=yes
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
        config-updater)
            # run.sh builds it with --config_restart=no: landing the config
            # restarts no block, so it needs no validator-idle gate.
            gated=no
            ;;
        lb|proxy|gossip)
            ;;
        mmm)
            # New MMM blocks have no selector or old-LB status route. The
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

    # Every deploy pins this release's image by the digest the builder
    # recorded, with the pin's signature file. The future-image preflight runs
    # before the images exist, so it checks no image and pins none.
    if [[ "${3:-}" != preflight || "${4:-}" != future ]]; then
        local digest
        release_image_digest "$service" || return $?
        digest="$REPLY"
        release_image_pin_signatures "$service" "$digest" || return $?
        deploy_args+=("--image-digest=$digest" "--image-signatures=$REPLY")
    fi

    # Preflight uses precisely the same classification and guard arguments as
    # promotion. Warpctl exits before all external writes/announcements.
    if [[ "${3:-}" = preflight ]]; then
        deploy_args+=(--preflight)
        if [[ "${4:-}" = future ]]; then deploy_args+=(--allow-missing-image); fi
    elif [[ "$gated" = yes ]]; then
        validator_idle_gate "$service" "$percent" || return $?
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
    # Proxy closes every wave (2026-12-09): restarting all of its blocks in
    # one pass made their clients reconnect at once and slowed the api, so a
    # quarter of them restarts per wave, with the wave's sample, stage wait
    # and the next wave's other promotions before the next quarter. Like lb,
    # proxy cannot use --only-older, so each later wave selects the blocks the
    # earlier waves promoted again: that rewrites their deployment selectors
    # to the same version and retags them, and a block's worker restarts it
    # only when its selector's version changes, so each block restarts once.
    staged_services=(mmm lb taskworker api connect web app mcp proxy)
    # Gossip has no status route and stays a single pass at 100%.
    single_pass_services=(gossip)

    # Every image this rollout deploys must have its recorded digest and a
    # signed pin before the first promotion: a release missing one deploys
    # nothing. The digests go to the release's messages, so a later hand
    # rollout or rollback can pin the same content.
    local -a pinned_images
    local digest
    for service in config-updater grafana "${staged_services[@]}" "${single_pass_services[@]}"; do
        release_image_digest "$service" || return $?
        digest="$REPLY"
        release_image_pin_signatures "$service" "$digest" || return $?
        pinned_images+=("${service} ${digest}")
    done
    builder_message "${BUILD_ENV} \`${EXTERNAL_WARP_VERSION}\` image digests (warpctl deploy --image-digest): \`\`\`${(F)pinned_images}\`\`\`"

    warp_rollout_sample 0 || return $?

    # Request the complete config rollout before any service-image rollout.
    # run.sh builds this config-updater with --config_restart=no, so landing
    # the config restarts nothing: each block takes it with its own wave
    # below, and a block the waves skip (--only-older) takes it at its next
    # deploy (see build_config_updater in run.sh).
    warp_rollout_deploy config-updater 100 || return $?
    warp_rollout_deploy grafana 100 || return $?

    for percent in 25 50 75 100; do
        for service in "${staged_services[@]}"; do
            warp_rollout_deploy "$service" "$percent" || return $?
        done

        if (( percent == 100 )); then
            for service in "${single_pass_services[@]}"; do
                warp_rollout_deploy "$service" 100 || return $?
            done
        fi

        warp_rollout_sample "$percent" || return $?
        if (( percent < 100 )); then
            sleep "$STAGE_SECONDS" || return $?
        fi
    done
}
