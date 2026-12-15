#!/usr/bin/env zsh

# SN25 epoch close freeze: no deploy or Main migration from shortly before a
# settlement epoch ends until the ended epoch's root is committed.
#
# Each SN25 settlement epoch ends at a boundary block B of the coordinator,
# and the taskworker then closes the epoch and builds and commits its payout
# root inside the epoch's root commit window (B plus the epoch policy's
# rootCommitWindowBlocks). Restarts, migrations and deploys inside that span
# have cost roots before: three of the seven roots up to 2026-12-14 missed.
# So no step of the rollout restarts a service, and run.sh does not migrate
# Main, from LEAD before B (CLOSE_LEAD for the taskworker and Main's
# migration, which run the close and hold its data; plus the step's own
# settling time) until the ended epoch's commit is confirmed (sn
# EPOCH-CLOSE-AUTONOMY.md A7, freeze as code). Nothing here names a date:
#   - the epoch, B, the ended epoch's boundary and its root commit window come
#     from the coordinator on the public Finney EVM RPC (currentEpoch,
#     epochEndBlock, policyAt) at every check, from the first RPC that answers
#     both reads;
#   - once B has passed, the commit counts as confirmed when the taskworkers'
#     newest epoch-step report (urnetwork_st_publish_step_*, server
#     controller/st_publish_step_metrics.go), fresh and sampled at least five
#     minutes after B, lists neither the ended epoch's close nor its commit as
#     outstanding: the report drops them when the commit concludes, and when
#     the window has closed 15 minutes before (the commit then reports missed).
#     The span ends at that window close plus 15 minutes in any case.
# Away from both spans only the chain is read, so the report's health cannot
# hold a rollout there.
#
# Fail closed: a coordinator neither RPC answers consistently, or, inside an
# ended epoch's window, a report that cannot be read, is stale or predates
# the boundary, counts as frozen. A gate polls every 5 minutes (every minute
# while unreadable) and announces its first wait; after 10 hours frozen, or 30
# minutes unreadable, it stops the rollout with an error before its step, and
# nothing more is deployed.
#
# EPOCH_FREEZE_OVERRIDE is the owner's override: set to a written reason (not
# a bare 1, yes or true) it lets every gated step through, and each one that
# it lets into a freeze is announced with that reason. Settlement runs only
# on Main, so the gate reads only for BUILD_ENV main.
EPOCH_FREEZE_RPC_URLS=(https://lite.chain.opentensor.ai https://archive.chain.opentensor.ai)
# the SN25 coordinator proxy (sn mainnet/LAUNCH.md)
EPOCH_FREEZE_COORDINATOR=0xc18925925e2b7bb9059b7d696b8c92762ae86406
EPOCH_FREEZE_BLOCK_SECONDS=12
EPOCH_FREEZE_LEAD_SECONDS=7200
# the taskworker runs the close, Main's migration can hold its tables; the
# close's scheduled rehearsal runs four hours before the boundary on the build
# that will close
EPOCH_FREEZE_CLOSE_LEAD_SECONDS=14400
# how long one step's restarts and drains go on after it starts
EPOCH_FREEZE_SETTLE_SECONDS=1800
# the epoch-step report's grace past a deadline before it reports a miss
EPOCH_FREEZE_WINDOW_GRACE_SECONDS=900
EPOCH_FREEZE_REPORT_MAX_AGE_SECONDS=900
EPOCH_FREEZE_REPORT_AFTER_SECONDS=300
# a known freeze lasts hours and is read every 5 minutes; an unreadable one
# every minute, to resume as soon as it reads again
EPOCH_FREEZE_POLL_SECONDS=300
EPOCH_FREEZE_UNREADABLE_POLL_SECONDS=60
EPOCH_FREEZE_FROZEN_CAP_SECONDS=36000
EPOCH_FREEZE_UNREADABLE_CAP_SECONDS=1800

epoch_freeze_now() {
    date -u +%s
}

# REPLY: the unix time $1 as month-day hour:minute UTC, by arithmetic alone
# (the civil calendar from days since 1970), so neither TZ nor a date or
# strftime implementation on the builder can change it.
epoch_freeze_time() {
    local -i t="$1" days seconds z era doe yoe doy mp day month
    days=$(( t / 86400 ))
    seconds=$(( t % 86400 ))
    z=$(( days + 719468 ))
    era=$(( z / 146097 ))
    doe=$(( z - era * 146097 ))
    yoe=$(( (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365 ))
    doy=$(( doe - (365 * yoe + yoe / 4 - yoe / 100) ))
    mp=$(( (5 * doy + 2) / 153 ))
    day=$(( doy - (153 * mp + 2) / 5 + 1 ))
    month=$(( mp < 10 ? mp + 3 : mp - 9 ))
    REPLY=$(printf '%02d-%02d %02d:%02dZ' "$month" "$day" $(( seconds / 3600 )) $(( seconds % 3600 / 60 )))
}

# Print the Prometheus answer to the instant query $1, read through Grafana's
# Mimir datasource with the vault's Grafana admin credential, which the helper
# writes to curl's stdin (as the validator-idle gate in deploy-rollout.zsh
# does). Exit 64 when the credential is unreadable, otherwise curl's exit.
epoch_freeze_prometheus() {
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

# reply: the results of the JSON-RPC batch $2 posted to $1, in id order; $3
# results, each a 0x-prefixed hex string, or a nonzero return.
epoch_freeze_batch() {
    local url="$1" body="$2" response results result
    local -i count="$3"
    response=$(curl -sS --fail --max-time 20 -X POST \
        -H 'Content-Type: application/json' \
        --data "$body" \
        "$url" 2>/dev/null) || return 1
    results=$(print -r -- "$response" | jq -r 'if type == "array" then sort_by(.id) | .[] | (.result // "") | tostring else error("not a batch answer") end' 2>/dev/null) || return 1
    reply=("${(@f)results}")
    (( ${#reply} == count )) || return 1
    for result in "${reply[@]}"; do
        [[ "$result" =~ '^0x[0-9a-fA-F]+$' ]] || return 1
    done
}

# REPLY: the 32-byte word $2 (from 0) of the ABI answer $1 as an integer,
# refused unless it is below 2^60.
epoch_freeze_word() {
    local hex="${1#0x}" word
    local -i index="$2"
    (( ${#hex} >= (index + 1) * 64 )) || return 1
    word="${hex[index * 64 + 1, index * 64 + 64]}"
    [[ "${word[1,49]}" =~ '^0+$' ]] || return 1
    REPLY=$(( 16#${word[50,64]} ))
}

# reply=(head epoch end previous_end previous_window) from the coordinator at
# the RPC $1: the head block, the current epoch, its boundary block, the
# previous epoch's boundary block and that epoch's root commit window in
# blocks. Nonzero when any read fails or the reads disagree.
epoch_freeze_chain_from() {
    local url="$1" body call head_hex epoch_word end_word previous_word policy_word
    local -i head epoch end previous_end previous_window
    call='{"jsonrpc":"2.0","id":%d,"method":"eth_call","params":[{"to":"'"$EPOCH_FREEZE_COORDINATOR"'","data":"%s"},"latest"]}'
    body="[{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"eth_blockNumber\",\"params\":[]},$(printf "$call" 2 0x76671808)]"
    epoch_freeze_batch "$url" "$body" 2 || return 1
    head_hex="${reply[1]}"
    epoch_word="${reply[2]}"
    [[ "$head_hex" =~ '^0x[0-9a-fA-F]{1,15}$' ]] || return 1
    head=$(( 16#${head_hex#0x} ))
    # currentEpoch()
    epoch_freeze_word "$epoch_word" 0 || return 1
    epoch=$REPLY
    (( epoch >= 1 )) || return 1
    # epochEndBlock(epoch), epochEndBlock(epoch - 1), policyAt(epoch - 1)
    body="[$(printf "$call" 1 "0xc5419226$(printf '%064x' "$epoch")"),$(printf "$call" 2 "0xc5419226$(printf '%064x' $(( epoch - 1 )))"),$(printf "$call" 3 "0xb9a7f076$(printf '%064x' $(( epoch - 1 )))")]"
    epoch_freeze_batch "$url" "$body" 3 || return 1
    end_word="${reply[1]}"
    previous_word="${reply[2]}"
    policy_word="${reply[3]}"
    epoch_freeze_word "$end_word" 0 || return 1
    end=$REPLY
    epoch_freeze_word "$previous_word" 0 || return 1
    previous_end=$REPLY
    # PolicySnapshot: policyHash, effectiveEpoch, effectiveBlock, epochBlocks,
    # rootCommitWindowBlocks, ...
    epoch_freeze_word "$policy_word" 4 || return 1
    previous_window=$REPLY
    # the head and the calls are read moments apart; anything more than a few
    # blocks out of the epoch is not this chain's clock
    (( previous_end < end && previous_end <= head + 5 && head < end + 5 )) || return 1
    reply=("$head" "$epoch" "$end" "$previous_end" "$previous_window")
}

# reply=(sample outstanding deadline) from the taskworkers' newest epoch-step
# report: its sample time, how many of epoch $1's close and commit steps it
# lists outstanding, and the commit's deadline (0 when none). REPLY says why
# when the report is unreadable.
epoch_freeze_report() {
    local epoch="$1" answer line
    local -i code
    answer=$(epoch_freeze_prometheus "{__name__=~\"urnetwork_st_publish_step_(sample|outstanding_since|deadline)_timestamp_seconds\",env=\"${BUILD_ENV}\",service=\"taskworker\"}")
    code=$?
    if (( code == 64 )); then
        REPLY="the Grafana admin credential is unreadable"
        return 1
    elif (( code != 0 )); then
        REPLY="the epoch-step report is unreadable (Grafana curl exit $code)"
        return 1
    fi
    line=$(print -r -- "$answer" | jq -r --arg epoch "$epoch" '
        def process: [.metric.block // "", .metric.host // "", .metric.instance // ""];
        if .status != "success" then error("query failed") else . end
        | .data.result as $result
        | ([$result[] | select(.metric.__name__ == "urnetwork_st_publish_step_sample_timestamp_seconds")] | max_by(.value[1] | tonumber)) as $sample
        | if $sample == null then "none" else
            ($sample | process) as $process
            | [($sample.value[1] | tonumber | floor),
               ([$result[] | select(.metric.__name__ == "urnetwork_st_publish_step_outstanding_since_timestamp_seconds" and .metric.epoch == $epoch and (.metric.step == "v2close" or .metric.step == "v2commit") and (process == $process))] | length),
               ([$result[] | select(.metric.__name__ == "urnetwork_st_publish_step_deadline_timestamp_seconds" and .metric.epoch == $epoch and .metric.step == "v2commit" and (process == $process)) | .value[1] | tonumber | floor] | max // 0)]
            | map(tostring) | join(" ")
          end' 2>/dev/null)
    if (( $? != 0 )) || [[ -z "$line" ]]; then
        REPLY="the epoch-step report is unreadable (not a Prometheus answer)"
        return 1
    fi
    if [[ "$line" = none ]]; then
        REPLY="no taskworker reports the epoch steps"
        return 1
    fi
    reply=("${(@s: :)line}")
    if (( ${#reply} != 3 )) || [[ ! "${reply[1]}${reply[2]}${reply[3]}" =~ '^[0-9]+$' ]]; then
        REPLY="the epoch-step report is unreadable (unexpected values)"
        return 1
    fi
}

# One reading for a step whose span starts $1 seconds before a boundary and
# that settles for $2 seconds after it starts. Sets epoch_freeze_state (clear,
# frozen or unreadable) and epoch_freeze_reason.
epoch_freeze_check() {
    local -i lead="$1" settle="$2" now head epoch end previous_end previous_window
    local -i end_time previous_time close_time freeze_time sample outstanding deadline
    local url end_text close_text freeze_text
    epoch_freeze_state=unreadable
    now=$(epoch_freeze_now)
    reply=()
    for url in "${EPOCH_FREEZE_RPC_URLS[@]}"; do
        epoch_freeze_chain_from "$url" && break
        reply=()
    done
    if (( ${#reply} != 5 )); then
        epoch_freeze_reason="the SN25 coordinator's epoch clock is unreadable (no RPC answered consistently)"
        return 0
    fi
    head=${reply[1]}
    epoch=${reply[2]}
    end=${reply[3]}
    previous_end=${reply[4]}
    previous_window=${reply[5]}
    end_time=$(( now + (end - head) * EPOCH_FREEZE_BLOCK_SECONDS ))
    previous_time=$(( now + (previous_end - head) * EPOCH_FREEZE_BLOCK_SECONDS ))
    close_time=$(( now + (previous_end + previous_window - head) * EPOCH_FREEZE_BLOCK_SECONDS + EPOCH_FREEZE_WINDOW_GRACE_SECONDS ))
    freeze_time=$(( end_time - lead ))
    if (( now < close_time )); then
        # inside the ended epoch's window: frozen until its root is committed
        epoch_freeze_time "$close_time"
        close_text="$REPLY"
        if ! epoch_freeze_report $(( epoch - 1 )); then
            epoch_freeze_reason="epoch $(( epoch - 1 )) ended at block ${previous_end} and its root commit cannot be confirmed: ${REPLY}; frozen until it can be, or ${close_text} at the latest (head ${head})"
            return 0
        fi
        sample=${reply[1]}
        outstanding=${reply[2]}
        deadline=${reply[3]}
        if (( now - sample > EPOCH_FREEZE_REPORT_MAX_AGE_SECONDS )); then
            epoch_freeze_reason="epoch $(( epoch - 1 )) ended at block ${previous_end} and its root commit cannot be confirmed: the newest epoch-step report is $(( now - sample )) s old; frozen until it can be, or ${close_text} at the latest (head ${head})"
            return 0
        fi
        if (( sample < previous_time + EPOCH_FREEZE_REPORT_AFTER_SECONDS )); then
            epoch_freeze_reason="epoch $(( epoch - 1 )) ended at block ${previous_end} and no epoch-step report since its boundary can confirm its root commit yet; frozen until one does, or ${close_text} at the latest (head ${head})"
            return 0
        fi
        if (( outstanding > 0 )); then
            if (( deadline > 0 )); then
                epoch_freeze_time "$deadline"
                close_text="$REPLY, when its root commit window closes"
            fi
            epoch_freeze_state=frozen
            epoch_freeze_reason="epoch $(( epoch - 1 )) ended at block ${previous_end} and its root is not committed yet; frozen until it is, or ${close_text} at the latest (head ${head})"
            return 0
        fi
    fi
    epoch_freeze_time "$end_time"
    end_text="$REPLY"
    epoch_freeze_time "$freeze_time"
    freeze_text="$REPLY"
    if (( now + settle >= freeze_time )); then
        epoch_freeze_state=frozen
        epoch_freeze_reason="epoch ${epoch} ends at block ${end} (~${end_text}); frozen from ${freeze_text}, $(( lead / 60 )) min before, with $(( settle / 60 )) min for the step to settle, until its root is committed (head ${head})"
        return 0
    fi
    epoch_freeze_time $(( freeze_time - settle ))
    epoch_freeze_state=clear
    epoch_freeze_reason="epoch ${epoch} ends at block ${end} (~${end_text}); this step may start until ${REPLY} (head ${head})"
}

# Wait until the epoch freeze lets the step $1 start. $2 is close for a step
# that runs or holds the close (the taskworker, Main's migration), otherwise
# empty. Returns nonzero when the step must not start: the freeze or an
# unreadable clock outlasted its cap (75), an override without a reason (64),
# or an interrupted wait. Sets epoch_freeze_waited to 1 when it waited, so a
# caller can repeat the checks that the wait made stale.
epoch_freeze_gate() {
    local label="$1" scope="${2:-}"
    local -i lead=EPOCH_FREEZE_LEAD_SECONDS started now waited announced=0 unreadable_since=0
    local override="${EPOCH_FREEZE_OVERRIDE:-}"
    epoch_freeze_waited=0
    [[ "${BUILD_ENV:-}" = main ]] || return 0
    [[ "$scope" = close ]] && lead=EPOCH_FREEZE_CLOSE_LEAD_SECONDS
    if [[ -n "$override" ]]; then
        if [[ "${(L)override}" = (1|y|yes|true|on|override) ]]; then
            builder_message "error: ${label}: EPOCH_FREEZE_OVERRIDE must give the reason for overriding the SN25 epoch freeze, not '${override}'; the step does not start"
            return 64
        fi
        epoch_freeze_check "$lead" "$EPOCH_FREEZE_SETTLE_SECONDS"
        if [[ "$epoch_freeze_state" != clear ]]; then
            builder_message "warning: ${label} starts inside the SN25 epoch freeze on the owner's override (${override}): ${epoch_freeze_reason}"
        else
            print -r -- "${label}: epoch freeze clear: ${epoch_freeze_reason}"
        fi
        return 0
    fi
    started=$(epoch_freeze_now)
    while true; do
        epoch_freeze_check "$lead" "$EPOCH_FREEZE_SETTLE_SECONDS"
        now=$(epoch_freeze_now)
        waited=$(( now - started ))
        if [[ "$epoch_freeze_state" = clear ]]; then
            if (( announced )); then
                builder_message "${label}: the SN25 epoch freeze is over after $(( (waited + 59) / 60 )) min: ${epoch_freeze_reason}"
            else
                print -r -- "${label}: epoch freeze clear: ${epoch_freeze_reason}"
            fi
            return 0
        fi
        if [[ "$epoch_freeze_state" = unreadable ]]; then
            (( unreadable_since )) || unreadable_since=$now
            if (( now - unreadable_since >= EPOCH_FREEZE_UNREADABLE_CAP_SECONDS )); then
                builder_message "error: ${label} does not start: the SN25 epoch freeze has been unreadable for $(( (now - unreadable_since) / 60 )) min (${epoch_freeze_reason}). Nothing more is deployed by this run; deploy by hand once the freeze reads clear, or the owner sets EPOCH_FREEZE_OVERRIDE to a reason."
                return 75
            fi
        else
            unreadable_since=0
        fi
        if (( waited >= EPOCH_FREEZE_FROZEN_CAP_SECONDS )); then
            builder_message "error: ${label} does not start: the SN25 epoch freeze still holds after $(( waited / 60 )) min (${epoch_freeze_reason}). Nothing more is deployed by this run; deploy by hand once the freeze reads clear, or the owner sets EPOCH_FREEZE_OVERRIDE to a reason."
            return 75
        fi
        if (( ! announced )); then
            announced=1
            epoch_freeze_waited=1
            builder_message "${label}: waiting for the SN25 epoch freeze: ${epoch_freeze_reason}"
        else
            print -r -- "${label}: still waiting for the SN25 epoch freeze ($(( waited / 60 )) min): ${epoch_freeze_reason}"
        fi
        if [[ "$epoch_freeze_state" = unreadable ]]; then
            sleep "$EPOCH_FREEZE_UNREADABLE_POLL_SECONDS" || return $?
        else
            sleep "$EPOCH_FREEZE_POLL_SECONDS" || return $?
        fi
    done
}
