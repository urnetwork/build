// SPDX-License-Identifier: MPL-2.0

package allbuild

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

const rolloutHarness = `
set -u

event_log="$1"
sample_count_file="$2"
build_home="$3"
rollout_source="$4"
fake_home="$5"
: > "$event_log"

# The validator-idle gate reads its Grafana credential from WARP_HOME's vault.
# Point it at a fixture so no test can read a deployment vault.
export WARP_HOME="$fake_home"
unset WARP_VAULT_HOME
if [[ "${FAKE_VAULT:-present}" = present ]]; then
    mkdir -p "$fake_home/vault/main"
    print -r -- "grafana:
  admin_password: '$FAKE_PASSWORD'" > "$fake_home/vault/main/grafana.yml"
fi
clock_file="$fake_home/clock"
rpc_count_file="$fake_home/rpc-count"
grafana_count_file="$fake_home/grafana-count"
# A release that rolls connect in waves starts at 20:00Z on 2026-12-09, so it
# comes to connect inside a window; every other one at 07:06:40Z.
fake_start="${FAKE_CLOCK_START:-${${FAKE_WARP_VERSION:+1796846400}:-1796800000}}"
print -r -- "$fake_start" > "$clock_file"
print -r -- 0 > "$rpc_count_file"
print -r -- 0 > "$grafana_count_file"
freeze_rpc_count_file="$fake_home/freeze-rpc-count"
freeze_report_count_file="$fake_home/freeze-report-count"
print -r -- 0 > "$freeze_rpc_count_file"
print -r -- 0 > "$freeze_report_count_file"

record_event() {
    printf '%s' "$1" >> "$event_log"
    shift
    for argument in "$@"; do
        printf '\t%s' "$argument" >> "$event_log"
    done
    printf '\n' >> "$event_log"
}

warpctl() {
    record_event warpctl "$@"

    # the env's services.yml, as warp's loader reads it: CONFIG_SERVICES, in the order given
    if [[ "$1" = ls && "$2" = config-services ]]; then
        if [[ -n "${FAIL_CONFIG_SERVICES:-}" ]]; then
            return "$FAIL_CONFIG_SERVICES"
        fi
        local listed
        for listed in ${(z)CONFIG_SERVICES-api connect dnssigner-edge-b dns dnssigner-edge-a searchsigner feedback}; do
            printf '%s\n' "$listed"
        done
        return 0
    fi

    # the hosts' log of config-updater's closing lines, as warpctl prints it: CONFIG_COMPLETE and CONFIG_FAILED hold
    # <host>:<seconds after the rollout's start>, and CONFIG_LOG=fail refuses the log
    if [[ "$1" = logs ]]; then
        local entry line
        if [[ "${CONFIG_LOG:-ok}" = fail ]]; then
            return 2
        fi
        for entry in ${(z)CONFIG_FAILED-} ${(z)CONFIG_COMPLETE-edge-a:0 edge-b:0 edge-c:0}; do
            (( $(fake_now) >= fake_start + ${entry#*:} )) || continue
            line="Config version ${CONFIG_LOG_VERSION:-$WARP_VERSION} is complete."
            if [[ " ${CONFIG_FAILED-} " = *" $entry "* ]]; then
                line="Config version $WARP_VERSION failed: no space left on device"
            fi
            [[ "$line" = *"${4#--query=}"* ]] || continue
            printf '[%s][config-updater][%s][cid:0123456789ab][2026-12-25T01:02:03.000000Z]2026/12/25 01:02:03 main.go:120: %s\n' "$entry" "${entry%%:*}" "$line"
        done
        return 0
    fi

    if [[ "$1" = ls && "$2" = versions && "$4" = connect && $# = 4 ]]; then
        fake_connect_list
        return $?
    fi

    if [[ "$1" = ls ]]; then
        local sample_index=0
        if [[ -r "$sample_count_file" ]]; then
            read sample_index < "$sample_count_file"
        fi
        (( sample_index += 1 ))
        printf '%d\n' "$sample_index" > "$sample_count_file"
        if [[ -n "${FAIL_SAMPLE_INDEX:-}" && "$sample_index" = "$FAIL_SAMPLE_INDEX" ]]; then
            return "${FAIL_CODE:-41}"
        fi
        printf 'sample-%d\n' "$sample_index"
        return 0
    fi

    if [[ -n "${FAIL_SERVICE:-}" && "$3" = "$FAIL_SERVICE" && "$5" = "${FAIL_BLOCK:---percent=${FAIL_PERCENT:-}}" ]]; then
        return "${FAIL_CODE:-37}"
    fi

    # one block of config-updater a host
    if [[ "$1" = deploy && "$3" = config-updater ]]; then
        local host
        printf 'Selected version %s\n' "$4" >&2
        for host in ${(z)CONFIG_HOSTS-edge-a edge-b edge-c}; do
            printf 'Deployed registry/main-config-updater:%s -> registry/main-config-updater:%s-latest\n' "${4/+/-}" "$host" >&2
        done
    fi

    # a preflight promotes nothing
    if [[ "$1" = deploy && "$3" = connect && "$*" != *--preflight* ]]; then
        fake_connect_deploy "$4" "$5"
    fi
}

# The fake connect fleet. Blocks beta and g1-g4, with FAKE_CONNECT_CLIENTS
# clients each, start on an older build; FAKE_CONNECT_ON_RELEASE blocks start
# on the release and FAKE_CONNECT_NEWER blocks on a newer build, which
# --only-older leaves alone. A promoted block's old process moves its clients
# off over FAKE_DRAIN_SECONDS (FAKE_STUCK_DRAIN blocks never do), and its
# clients' reconnects load Main for FAKE_WAVE_SECONDS: the share of all
# clients reconnecting (the wave's pressure) sets the api's share over 5 s,
# PgBouncer's waiting clients and the oldest debit, calibrated on the
# 2026-12-15 (one block: about 3.5%, 340 waiting) and 2026-12-17 (every block
# within 10 minutes: about 13%, 900-1700 waiting) rollouts. For the first
# FAKE_DB_BUSY_FOR seconds Main is busy whatever connect does.
# A client counts as fake_connect_residents_percent/100 residents, which its
# block's drain moves within 270 s. The FAKE_CONNECT_PACED blocks run builds
# whose six processes publish and keep a pace of 40 residents a second at
# most, so their drains take longer and load Main in proportion to the rate.
# The database primary's CPU busy is FAKE_DB_CPU (a quiet night's 0.65 when
# unset; with FAKE_DB_CPU_FOR, only for that many seconds from the rollout's
# start, then 0.65), plus 0.16 for 570 residents a second moving, what a block
# of 154k residents added on 2026-12-21. A busy Main (FAKE_DB_BUSY_FOR) is at
# 0.90 or more.
# In this model a client takes 2 ms of connect's processor time a second on
# every build, but 3 ms on g1, so that blocks differ by more than the limit,
# and each block's processes take 2 s a second besides. On the release a client
# takes FAKE_CLIENT_CPU times as much, with FAKE_CLIENT_CPU_FOR only for that
# many seconds from the rollout's start.
fake_connect_blocks=(beta g1 g2 g3 g4)
fake_connect_residents_percent=173
typeset -A fake_connect_clients
for entry in ${=FAKE_CONNECT_CLIENTS:-beta:2700 g1:63000 g2:68000 g3:68500 g4:67000}; do
    fake_connect_clients[${entry%%:*}]=${entry#*:}
done
connect_versions_file="$fake_home/connect-versions"
connect_deploys_file="$fake_home/connect-deploys"
: > "$connect_deploys_file"

fake_connect_list() {
    local block version
    [[ -n "${FAIL_CONNECT_LIST:-}" ]] && return 47
    print -r -- "[connect]"
    while read block version; do
        print -r -- "[connect][$block] $version"
    done < "$connect_versions_file"
}

fake_connect_version_of() {
    local block version
    while read block version; do
        [[ "$block" = "$1" ]] && print -r -- "$version"
    done < "$connect_versions_file"
}

# REPLY: the blocks on the release, as the gate's Prometheus alternation.
fake_connect_promoted() {
    local block version
    local -a promoted
    while read block version; do
        [[ "$version" = "$WARP_VERSION" ]] && promoted+=("$block")
    done < "$connect_versions_file"
    REPLY="${(j:|:)promoted}"
}

# reply: how fast block $1's drain moves its residents (a second), and over how
# many seconds.
fake_connect_drain() {
    local residents=$(( fake_connect_clients[$1] * fake_connect_residents_percent / 100.0 )) rate
    local -i seconds=${FAKE_DRAIN_SECONDS:-300}
    rate=$(( residents / 270.0 ))
    if [[ " ${FAKE_CONNECT_PACED:-} " = *" $1 "* ]] && (( rate > 240 )); then
        rate=240.0
        seconds=$(( residents / rate ))
    fi
    reply=("$rate" "$seconds")
}

# Main's health at the fake now, with the blocks in the alternation $1 as the
# promoted ones: sets sim_api, sim_pgbouncer, sim_debit, sim_db_cpu,
# sim_clients, sim_old and sim_pressure.
fake_connect_model() {
    local promoted="|$1|" block t n rate
    local -a reply
    local -i now age total=0 drain wave
    local pressure=0.0 old=0.0 db_cpu=0.65
    now=$(fake_now)
    if [[ -n "${FAKE_DB_CPU:-}" ]] && { [[ -z "${FAKE_DB_CPU_FOR:-}" ]] || (( now < fake_start + FAKE_DB_CPU_FOR )); }; then
        db_cpu=$FAKE_DB_CPU
    fi
    for block in $fake_connect_blocks; do
        (( total += fake_connect_clients[$block] ))
    done
    while read block t; do
        n=${fake_connect_clients[$block]}
        age=$(( now - t ))
        fake_connect_drain "$block"
        rate=$reply[1]
        drain=$reply[2]
        wave=${FAKE_WAVE_SECONDS:-$(( drain + 120 ))}
        if [[ "$promoted" = *"|$block|"* ]]; then
            if [[ " ${FAKE_STUCK_DRAIN:-} " = *" $block "* ]]; then
                old=$(( old + n ))
            elif (( age < drain )); then
                old=$(( old + n * (1.0 - age * 1.0 / drain) ))
            fi
        fi
        if (( age < wave )); then
            # the share of all clients reconnecting, less when paced
            pressure=$(( pressure + rate * 270.0 * 100.0 / fake_connect_residents_percent / total ))
            db_cpu=$(( db_cpu + 0.16 * rate / 570.0 ))
        fi
    done < "$connect_deploys_file"
    sim_api=$(( 0.01 + 15.0 * pressure ))
    sim_pgbouncer=$(( 10.0 + 1300.0 * pressure ))
    sim_debit=$(( 120.0 + 500.0 * pressure ))
    sim_db_cpu=$db_cpu
    if (( now < fake_start + ${FAKE_DB_BUSY_FOR:-0} )); then
        (( sim_api < 3.0 )) && sim_api=3.0
        (( sim_pgbouncer < 600.0 )) && sim_pgbouncer=600.0
        (( sim_debit < 400.0 )) && sim_debit=400.0
        (( sim_db_cpu < 0.90 )) && sim_db_cpu=0.90
    fi
    sim_clients=$total
    sim_old=$old
    sim_pressure=$pressure
}

# Promote connect blocks as warpctl deploy --only-older does: a block on the
# release or a newer build stays. Each restart prints a SIM line: the block,
# the seconds since the rollout began, Main's health and the share of clients
# still on older processes of the promoted blocks when it restarts, and the
# share of all clients reconnecting and the database primary's CPU once it has.
fake_connect_deploy() {
    local version="$1" target="$2" block current before line
    local -a targets
    local -i count
    if [[ "$target" = --percent=* ]]; then
        count=$(( (${#fake_connect_blocks} * ${target#--percent=} + 99) / 100 ))
        targets=("${(@)fake_connect_blocks[1,count]}")
    else
        targets=("$target")
    fi
    for block in $targets; do
        current=$(fake_connect_version_of "$block")
        [[ "$current" = "$version" || "$current" = 2099.* ]] && continue
        fake_connect_promoted
        fake_connect_model "$REPLY"
        before=$(printf '%.3f\t%.1f\t%.1f\t%.3f\t%.3f' "$sim_api" "$sim_pgbouncer" "$sim_debit" "$sim_db_cpu" $(( sim_old * 100.0 / sim_clients )))
        {
            while read line; do
                if [[ "${line%% *}" = "$block" ]]; then
                    print -r -- "$block $version"
                else
                    print -r -- "$line"
                fi
            done < "$connect_versions_file"
        } > "$connect_versions_file.next"
        mv "$connect_versions_file.next" "$connect_versions_file"
        print -r -- "$block $(fake_now)" >> "$connect_deploys_file"
        fake_connect_promoted
        fake_connect_model "$REPLY"
        printf 'SIM\twave\t%s\t%d\t%s\t%.4f\t%.3f\n' "$block" $(( $(fake_now) - fake_start )) "$before" "$sim_pressure" "$sim_db_cpu"
    done
}

# The processor time a second of block $1's processes with $2 clients, whose
# clients take $3 times what they take on an older build.
fake_connect_cpu() {
    local each=0.002
    [[ "$1" = g1 ]] && each=0.003
    REPLY=$(printf '%.6g' $(( 2 + $2 * each * $3 )))
}

# One series of block $2, labeled check=$1, with the value $3.
fake_block_series() {
    printf '{"metric":{"check":"%s","block":"%s"},"value":[%d,"%s"]},' "$1" "$2" "$(fake_now)" "$3"
}

# Each block's connected clients and processor time over the last 5 minutes, of
# its processes on the release and of the others: the four expressions the
# query $1 must hold. FAKE_HEALTH norelease: a promoted block reports nothing;
# nocpu: it reports its clients only.
fake_connect_cpu_series() {
    local cpu='rate(process_cpu_seconds_total{env="main",job="connect"}[5m])'
    local clients='avg_over_time(urnetwork_connect_connected_clients{env="main",job="connect"}[5m])'
    local release="on (host, block, instance) urnetwork_build_info{env=\"main\",service=\"connect\",version=\"$WARP_VERSION\"}"
    local growth=${FAKE_CLIENT_CPU:-1.0} block old
    local side expression
    local -A expected
    expected=(
        release_cpu "$cpu and $release" release_clients "$clients and $release"
        other_cpu "$cpu unless $release" other_clients "$clients unless $release"
    )
    for side expression in "${(@kv)expected}"; do
        [[ "$1" = *"label_replace(sum by (block) ($expression), \"check\", \"$side\", \"\", \"\")"* ]] || return 1
    done
    if [[ -n "${FAKE_CLIENT_CPU_FOR:-}" ]] && (( $(fake_now) >= fake_start + FAKE_CLIENT_CPU_FOR )); then
        growth=1.0
    fi
    for block in $fake_connect_blocks; do
        if [[ "$(fake_connect_version_of "$block")" != "$WARP_VERSION" ]]; then
            fake_connect_cpu "$block" "$fake_connect_clients[$block]" 1.0
            fake_block_series other_cpu "$block" "$REPLY"
            fake_block_series other_clients "$block" "$fake_connect_clients[$block]"
            continue
        fi
        # its old process lingers without clients
        fake_block_series other_cpu "$block" 2
        fake_block_series other_clients "$block" 0
        [[ "${FAKE_HEALTH:-ok}" = norelease ]] && continue
        fake_block_series release_clients "$block" "$fake_connect_clients[$block]"
        [[ "${FAKE_HEALTH:-ok}" = nocpu ]] && continue
        fake_connect_cpu "$block" "$fake_connect_clients[$block]" "$growth"
        fake_block_series release_cpu "$block" "$REPLY"
    done
}

# When the release first ran a connect process: at its first block's deploy, or
# two hours before the rollout for a block that starts on the release.
fake_release_seen() {
    local block t
    [[ -n "${FAKE_CONNECT_ON_RELEASE:-}" ]] && print -r -- $(( fake_start - 7200 )) && return 0
    read block t < "$connect_deploys_file" && print -r -- "$t"
}

# The connect waves' two questions about the time before the release: when it
# first ran, then each block's processor time and clients in the hour that
# ended 10 minutes earlier, with every block on an older build. FAKE_HEALTH
# noseen: Mimir does not know the release; nobefore: it has nothing from that
# hour. FAKE_CONNECT_NEW blocks did not exist then.
fake_before() {
    local series="" block
    local -i seen=$(fake_release_seen)
    if [[ "$1" = 'label_replace(min(min_over_time(timestamp(urnetwork_build_info{env="main",service="connect",version="'"$WARP_VERSION"'"})[7d:5m])), "check", "release_seen", "", "")' ]]; then
        [[ "${FAKE_HEALTH:-ok}" = noseen ]] || series=$(printf '{"metric":{"check":"release_seen"},"value":[%d,"%d.25"]},' "$(fake_now)" "$seen")
    elif [[ "$1" = 'label_replace(sum by (block) (rate(process_cpu_seconds_total{env="main",job="connect"}[1h] @ '$(( seen - 600 ))')), "check", "cpu", "", "") or label_replace(sum by (block) (avg_over_time(urnetwork_connect_connected_clients{env="main",job="connect"}[1h] @ '$(( seen - 600 ))')), "check", "clients", "", "")' ]]; then
        for block in $fake_connect_blocks; do
            [[ "${FAKE_HEALTH:-ok}" = nobefore || " ${FAKE_CONNECT_NEW:-} " = *" $block "* ]] && continue
            fake_connect_cpu "$block" "$fake_connect_clients[$block]" 1.0
            series+="$(fake_block_series cpu "$block" "$REPLY")$(fake_block_series clients "$block" "$fake_connect_clients[$block]")"
        done
    else
        record_event curl health bad-query
        return 22
    fi
    print -r -- "{\"status\":\"success\",\"data\":{\"resultType\":\"vector\",\"result\":[${series%,}]}}"
}

# The connect waves' reading of Main's health. FAKE_HEALTH: ok, fail (every
# read), nan (no usable api share), partial (no debit series), nodbcpu (no
# database primary CPU series), noresidents (the block reports none), or one
# of those of connect's processor time (above). As
# Prometheus does, it answers only the checks the query asks for: the database
# primary's CPU and a block's reconnects only to a query that asks for them.
fake_health() {
    local query="$1" promoted block residents pace rate
    local -a reply
    local -i now
    if [[ ! "$query" =~ 'block=~"([^"]*)",version!="([^"]*)"' || "${match[2]}" != "$WARP_VERSION" || "$query" != *'pgbouncer_pool_clients_waiting{env="main"}'* ]]; then
        record_event curl health bad-query
        return 22
    fi
    promoted="${match[1]}"
    record_event curl health
    case "${FAKE_HEALTH:-ok}" in
        fail) return 22 ;;
    esac
    now=$(fake_now)
    fake_connect_model "$promoted"
    # as Prometheus formats them
    sim_api=$(printf '%.6g' "$sim_api")
    sim_pgbouncer=$(printf '%.6g' "$sim_pgbouncer")
    sim_debit=$(printf '%.6g' "$sim_debit")
    sim_db_cpu=$(printf '%.6g' "$sim_db_cpu")
    sim_clients=$(printf '%.6g' "$sim_clients")
    sim_old=$(printf '%.6g' "$sim_old")
    [[ "${FAKE_HEALTH:-ok}" = nan ]] && sim_api=NaN
    printf '{"status":"success","data":{"resultType":"vector","result":[{"metric":{"check":"old_clients"},"value":[%d,"%s"]},{"metric":{"check":"connect_clients"},"value":[%d,"%s"]},' \
        "$now" "$sim_old" "$now" "$sim_clients"
    if [[ "${FAKE_HEALTH:-ok}" != partial ]]; then
        printf '{"metric":{"check":"debit_oldest_seconds"},"value":[%d,"%s"]},' "$now" "$sim_debit"
    fi
    if [[ "$query" = *'"check", "db_cpu"'* && "$query" != *'label_replace(1 - avg(rate(node_cpu_seconds_total{env="main",job="node",mode="idle"}[5m]) and on (host) (pg_replication_is_replica{env="main",job="postgres"} == 0)), "check", "db_cpu", "", "")'* ]]; then
        # the primary's CPU busy over 5 minutes, the primary found by its
        # exporter's replica flag rather than by a host name
        record_event curl health bad-query
        return 22
    fi
    if [[ "${FAKE_HEALTH:-ok}" != nodbcpu && "$query" = *'"check", "db_cpu"'* ]]; then
        printf '{"metric":{"check":"db_cpu"},"value":[%d,"%s"]},' "$now" "$sim_db_cpu"
    fi
    if [[ "$query" = *'"check", "reconnects"'* ]]; then
        # what each of the block's running processes moves a second: its
        # residents within 270 s, but no more than the pace it publishes
        [[ "$query" =~ 'urnetwork_connect_resident_clients\{env="main",job="connect",block="([^"]*)"\}' ]] && block="${match[1]}"
        residents="sum by (host, block, instance) (urnetwork_connect_resident_clients{env=\"main\",job=\"connect\",block=\"$block\"})"
        pace="(max by (host, block, instance) (urnetwork_connect_drain_migrations_per_second{env=\"main\",job=\"connect\",block=\"$block\"}) > 0)"
        rate="$residents / 270"
        if [[ -z "${fake_connect_clients[$block]:-}" || "$query" != *"label_replace(sum(($rate < $pace) or ($pace and $residents) or ($rate)), \"check\", \"reconnects\", \"\", \"\")"* ]]; then
            record_event curl health bad-query
            return 22
        fi
        if [[ "${FAKE_HEALTH:-ok}" != noresidents ]]; then
            fake_connect_drain "$block"
            printf '{"metric":{"check":"reconnects"},"value":[%d,"%.6g"]},' "$now" "$reply[1]"
        fi
    fi
    if [[ "$query" = *'"check", "release_cpu"'* ]] && ! fake_connect_cpu_series "$query"; then
        record_event curl health bad-query
        return 22
    fi
    printf '{"metric":{"check":"pgbouncer_waiting"},"value":[%d,"%s"]},{"metric":{"check":"api_slow_percent"},"value":[%d,"%s"]}]}}\n' \
        "$now" "$sim_pgbouncer" "$now" "$sim_api"
}

builder_message() {
    record_event message "$1"
}

# the burn check: clear unless BURN_AT_CHECK names the call that reports a burn
slo_burn_check() {
    local check_index=0
    if [[ -r "$sample_count_file.burn" ]]; then
        read check_index < "$sample_count_file.burn"
    fi
    (( check_index += 1 ))
    printf '%d\n' "$check_index" > "$sample_count_file.burn"
    record_event check-burn "$@"
    if [[ -n "${BURN_AT_CHECK:-}" && "$check_index" = "$BURN_AT_CHECK" ]]; then
        return 1
    fi
    return 0
}
SLO_BURN_CHECK=${SLO_BURN_CHECK-slo_burn_check}

# with signers in services.yml a release says whether it holds the zone; most of these don't
DNSEDGE_ROLLOUT=${DNSEDGE_ROLLOUT-0}

# Q-OPS-5's stop rule on connect's blocks: clean unless DNS_CHECK_CODE says otherwise, DNS_CHECK_AT names the call from
# which on it fails, or DNS_CHECK_LOST the one call that does
dns_rollout_receipt() {
    printf 'connect serving %s tcp+udp dns-canary clear\n' "${DNS_REPORTED_VERSION:-$WARP_VERSION}"
}
dns_legacy_status_receipt() {
    printf 'dnsedge-1/g1 serving %s tcp+udp dns-canary clear\n' "$WARP_VERSION"
}
dns_rollout_check() {
    local check_index=0
    if [[ -r "$sample_count_file.dns" ]]; then
        read check_index < "$sample_count_file.dns"
    fi
    (( check_index += 1 ))
    printf '%d\n' "$check_index" > "$sample_count_file.dns"
    record_event dns-check "$@"
    if [[ -n "${DNS_CHECK_AT:-}" ]] && (( check_index >= DNS_CHECK_AT )); then
        return 1
    fi
    if [[ -n "${DNS_CHECK_LOST:-}" && "$check_index" = "$DNS_CHECK_LOST" ]]; then
        return 1
    fi
    dns_rollout_receipt
    return "${DNS_CHECK_CODE:-0}"
}
DNS_ROLLOUT_CHECK=${DNS_ROLLOUT_CHECK-dns_rollout_check}

# The fake clock moves only when something sleeps.
fake_now() {
    local now
    read now < "$clock_file"
    print -r -- "$now"
}

# FAKE_CONNECT_NOW_AT seconds in, someone asks a waiting rollout to begin
# connect's waves; FAKE_HOTFIX is "seconds:block", a block that goes to a newer
# build meanwhile.
sleep() {
    record_event sleep "$1"
    local -i now
    read now < "$clock_file"
    (( now += $1 ))
    print -r -- $now > "$clock_file"
    if [[ -n "${FAKE_HOLD_AT:-}" ]] && (( now >= fake_start + FAKE_HOLD_AT )); then
        print -r -- "$FAKE_HOLD" > "$WARP_HOME/.release-hold"
    fi
    if [[ -n "${FAKE_CONNECT_NOW_AT:-}" ]] && (( now >= fake_start + FAKE_CONNECT_NOW_AT )); then
        : > "$WARP_HOME/connect-waves-now"
        FAKE_CONNECT_NOW_AT=""
        CONNECT_WAVE_WAIT_POLL_SECONDS=300
    fi
    if [[ -n "${FAKE_HOTFIX:-}" ]] && (( now >= fake_start + ${FAKE_HOTFIX%%:*} )); then
        local listed="$(sed "s/^${FAKE_HOTFIX#*:} .*/${FAKE_HOTFIX#*:} 2099.1.1+1/" "$connect_versions_file")"
        print -r -- "$listed" > "$connect_versions_file"
        FAKE_HOTFIX=""
    fi
}

date() {
    if [[ "$*" != "-u +%s" ]]; then
        record_event date "$@"
        return 2
    fi
    fake_now
}

# The fake chain starts FAKE_INTO blocks into native epoch 26833 (whose
# boundary is block 9683362) and makes a block every 12 fake seconds.
fake_head() {
    print -r -- $(( 9423802 + 360 * 721 + ${FAKE_INTO:-150} + ($(fake_now) - fake_start) / 12 ))
}

# The fake SN25 coordinator (the epoch freeze's clock): settlement epoch
# FAKE_SETTLE_EPOCH ends FAKE_SETTLE_END_IN blocks after the fake head's
# start, every epoch is 50400 blocks, and each epoch's root commit window is
# FAKE_SETTLE_WINDOW blocks. By default the boundaries are days away.
fake_start_head=$(( 9423802 + 360 * 721 + ${FAKE_INTO:-150} ))
fake_settle() {
    local -i head base passed=0
    head=$(fake_head)
    base=$(( fake_start_head + ${FAKE_SETTLE_END_IN:-30000} ))
    if (( head >= base )); then
        passed=$(( (head - base) / 50400 + 1 ))
    fi
    settle_epoch=$(( ${FAKE_SETTLE_EPOCH:-10} + passed ))
    settle_end=$(( base + passed * 50400 ))
}

fake_settle_end_of() {
    print -r -- $(( settle_end + ($1 - settle_epoch) * 50400 ))
}

# The freeze's JSON-RPC batches: the head and currentEpoch(), then
# epochEndBlock and policyAt. Answers come in reverse id order, as a batch
# answer may. FAKE_FREEZE_RPC: ok, fail (every RPC), litefail (only the
# first RPC) or garbage.
fake_freeze_rpc() {
    local host="$1" body="$2" request id data selector answers="" answer
    local -i calls call_argument
    read calls < "$freeze_rpc_count_file"
    (( calls += 1 ))
    print -r -- "$calls" > "$freeze_rpc_count_file"
    if [[ "${FAKE_FREEZE_EVENTS:-quiet}" = record ]]; then
        record_event curl freeze-rpc "$host"
    fi
    case "${FAKE_FREEZE_RPC:-ok}" in
        fail) return 7 ;;
        litefail) [[ "$host" = lite ]] && return 7 ;;
        garbage)
            print -r -- '[{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"busy"}}]'
            return 0
            ;;
    esac
    fake_settle
    for request in ${(f)"$(print -r -- "$body" | jq -r '.[] | "\(.id) \(.method) \(.params[0].data // "-") \(.params[0].to // "-")"')"}; do
        id=${${(s: :)request}[1]}
        data=${${(s: :)request}[3]}
        if [[ "${${(s: :)request}[2]}" = eth_blockNumber ]]; then
            answer=$(printf '"0x%x"' "$(fake_head)")
        elif [[ "${${(s: :)request}[4]}" != 0xc18925925e2b7bb9059b7d696b8c92762ae86406 ]]; then
            answer='"0x"'
        else
            selector=${data[1,10]}
            call_argument=$(( 16#${data[11,-1]:-0} ))
            case "$selector" in
                0x76671808) answer=$(printf '"0x%064x"' "$settle_epoch") ;;
                0xc5419226) answer=$(printf '"0x%064x"' "$(fake_settle_end_of "$call_argument")") ;;
                0xb9a7f076)
                    answer=$(printf '"0x%064x%064x%064x%064x%064x%064x%064x%064x%064x%064x%064x%064x%064x"' \
                        7 0 9240028 50400 "${FAKE_SETTLE_WINDOW:-1200}" 900 75 8 1 20 1200 0 0)
                    ;;
                *) answer='"0x"' ;;
            esac
        fi
        answers="{\"jsonrpc\":\"2.0\",\"id\":${id},\"result\":${answer}}${answers:+,}${answers}"
    done
    print -r -- "[$answers]"
}

# The taskworkers' epoch-step report (the freeze's commit check). The fake
# taskworker commits each ended epoch's root FAKE_COMMIT_AFTER blocks (150)
# after its boundary, unless the window (plus the report's 75-block grace)
# closes first; until then its newest report lists the epoch's close and
# commit outstanding. An older report of another process always lists them,
# so only the newest report may decide. FAKE_REPORT: ok, stale, fail or error.
fake_report() {
    local -i now head previous previous_end window sample deadline
    local outstanding=""
    now=$(fake_now)
    head=$(fake_head)
    fake_settle
    previous=$(( settle_epoch - 1 ))
    previous_end=$(fake_settle_end_of "$previous")
    window=${FAKE_SETTLE_WINDOW:-1200}
    sample=$(( now - 30 ))
    [[ "${FAKE_REPORT:-ok}" = stale ]] && sample=$(( now - 1200 ))
    deadline=$(( now + (previous_end + window - head) * 12 ))
    if (( head < previous_end + ${FAKE_COMMIT_AFTER:-150} && head < previous_end + window + 75 )); then
        outstanding=$(printf ',{"metric":{"__name__":"urnetwork_st_publish_step_outstanding_since_timestamp_seconds","env":"main","service":"taskworker","block":"g1","host":"edge-a","instance":"a1","epoch":"%d","step":"v2commit"},"value":[%d,"%d.5"]},{"metric":{"__name__":"urnetwork_st_publish_step_outstanding_since_timestamp_seconds","env":"main","service":"taskworker","block":"g1","host":"edge-a","instance":"a1","epoch":"%d","step":"v2close"},"value":[%d,"%d.5"]},{"metric":{"__name__":"urnetwork_st_publish_step_deadline_timestamp_seconds","env":"main","service":"taskworker","block":"g1","host":"edge-a","instance":"a1","epoch":"%d","step":"v2commit"},"value":[%d,"%d.5"]}' \
            "$previous" "$now" "$(( now - (head - previous_end) * 12 ))" "$previous" "$now" "$(( now - (head - previous_end) * 12 ))" "$previous" "$now" "$deadline")
    fi
    printf '{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"urnetwork_st_publish_step_sample_timestamp_seconds","env":"main","service":"taskworker","block":"g1","host":"edge-a","instance":"a1"},"value":[%d,"%d.25"]},{"metric":{"__name__":"urnetwork_st_publish_step_sample_timestamp_seconds","env":"main","service":"taskworker","block":"g2","host":"edge-b","instance":"b1"},"value":[%d,"%d.25"]},{"metric":{"__name__":"urnetwork_st_publish_step_outstanding_since_timestamp_seconds","env":"main","service":"taskworker","block":"g2","host":"edge-b","instance":"b1","epoch":"%d","step":"v2commit"},"value":[%d,"%d"]}%s]}}\n' \
        "$now" "$sample" "$now" "$(( sample - 600 ))" "$previous" "$now" "$(( now - 3600 ))" "$outstanding"
}

# The fake validator finalizes each native epoch's intent FAKE_FINALIZE blocks
# after its boundary; before that its newest intent is the previous epoch's,
# applied. FAKE_GRAFANA shapes its health gauges.
fake_gauges() {
    local -i now head offset epoch left into intent_epoch intent_status sample progress=1
    local host=validator-host sample_host=validator-host extra=""
    now=$(fake_now)
    head=$(fake_head)
    offset=$(( head - 9423802 ))
    epoch=$(( 26111 + (offset + 359) / 360 ))
    left=$(( (360 - offset % 360) % 360 ))
    into=$(( 360 - left ))
    if (( into >= ${FAKE_FINALIZE:-100} )); then
        intent_epoch=$epoch
        intent_status=2
    else
        intent_epoch=$(( epoch - 1 ))
        intent_status=3
    fi
    sample=$(( now - 30 ))
    case "${FAKE_GRAFANA:-ok}" in
        stale) sample=$(( now - 900 )) ;;
        twohosts) extra=",{\"metric\":{\"__name__\":\"urnetwork_sn_validator_intent_status\",\"env\":\"main\",\"host\":\"standby-host\"},\"value\":[$now,\"2\"]}" ;;
        splithosts) sample_host=standby-host ;;
    esac
    if [[ "${FAKE_GRAFANA:-ok}" = notok || "${FAKE_GRAFANA:-ok}" = nointent ]]; then
        [[ "${FAKE_GRAFANA:-ok}" = notok ]] && progress=0
        printf '{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"urnetwork_sn_validator_progress_ok","env":"main","host":"%s"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_sample_timestamp_seconds","env":"main","host":"%s"},"value":[%d,"%d.25"]}]}}\n' \
            "$host" "$now" "$progress" "$sample_host" "$now" "$sample"
        return 0
    fi
    printf '{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"urnetwork_sn_validator_intent_status","env":"main","host":"%s","job":"node"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_intent_native_epoch","env":"main","host":"%s","job":"node"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_progress_ok","env":"main","host":"%s","job":"node"},"value":[%d,"%d"]},{"metric":{"__name__":"urnetwork_sn_validator_sample_timestamp_seconds","env":"main","host":"%s","job":"node"},"value":[%d,"%d.388"]}%s]}}\n' \
        "$host" "$now" "$intent_status" "$host" "$now" "$intent_epoch" "$host" "$now" "$progress" "$sample_host" "$now" "$sample" "$extra"
}

# The gate's two external reads. Grafana must receive the credential on
# stdin as curl config, never in an argument.
curl() {
    local url="${@[-1]}" argument config
    local -i calls
    local body=""
    local -i index
    for (( index = 1; index < $#; index++ )); do
        [[ "${@[index]}" = --data ]] && body="${@[index + 1]}"
    done
    case "$url" in
        https://lite.chain.opentensor.ai|https://archive.chain.opentensor.ai)
            if [[ "$body" = '['* ]]; then
                fake_freeze_rpc "${${url#https://}%%.*}" "$body"
                return $?
            fi
            if [[ "$url" != https://lite.chain.opentensor.ai ]]; then
                record_event curl unexpected "$url"
                return 2
            fi
            record_event curl rpc
            read calls < "$rpc_count_file"
            (( calls += 1 ))
            print -r -- "$calls" > "$rpc_count_file"
            if [[ "${FAKE_RPC:-ok}" = fail ]] && (( calls <= ${FAKE_RPC_FAIL_CALLS:-1000000} )); then
                return 7
            fi
            if [[ "${FAKE_RPC:-ok}" = garbage ]]; then
                print -r -- '{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"busy"}}'
                return 0
            fi
            printf '{"jsonrpc":"2.0","result":"0x%x","id":1}\n' "$(fake_head)"
            ;;
        https://main-grafana.bringyour.com/api/datasources/proxy/uid/warp-mimir/api/v1/query)
            config=$(cat)
            for argument in "$@"; do
                if [[ "$argument" = *"$FAKE_PASSWORD"* || "$argument" = *"$FAKE_AUTH"* ]]; then
                    record_event curl grafana credential-in-argument
                    return 22
                fi
            done
            if [[ "$config" != "header = \"Authorization: Basic $FAKE_AUTH\"" ]]; then
                record_event curl grafana bad-auth
                return 22
            fi
            if [[ "$*" = *'query={__name__=~"urnetwork_st_publish_step_(sample|outstanding_since|deadline)_timestamp_seconds",env="main",service="taskworker"}'* ]]; then
                read calls < "$freeze_report_count_file"
                (( calls += 1 ))
                print -r -- "$calls" > "$freeze_report_count_file"
                if [[ "${FAKE_FREEZE_EVENTS:-quiet}" = record ]]; then
                    record_event curl freeze-report
                fi
                case "${FAKE_REPORT:-ok}" in
                    fail) return 22 ;;
                    error)
                        print -r -- '{"status":"error","errorType":"bad_data","error":"parse error"}'
                        return 0
                        ;;
                esac
                fake_report
                return 0
            fi
            for argument in "$@"; do
                case "$argument" in
                    query=*'"check", "old_clients"'*)
                        fake_health "${argument#query=}"
                        return $?
                        ;;
                    query=*'"check", "release_seen"'*|query=*' @ '*)
                        fake_before "${argument#query=}"
                        return $?
                        ;;
                esac
            done
            if [[ "$*" != *'query={__name__=~"urnetwork_sn_validator_(intent_status|intent_native_epoch|progress_ok|sample_timestamp_seconds)",env="main"}'* ]]; then
                record_event curl grafana bad-query
                return 22
            fi
            record_event curl grafana
            read calls < "$grafana_count_file"
            (( calls += 1 ))
            print -r -- "$calls" > "$grafana_count_file"
            case "${FAKE_GRAFANA:-ok}" in
                fail)
                    if (( calls <= ${FAKE_GRAFANA_FAIL_CALLS:-1000000} )); then
                        return 22
                    fi
                    ;;
                error)
                    print -r -- '{"status":"error","errorType":"bad_data","error":"parse error"}'
                    return 0
                    ;;
            esac
            fake_gauges
            ;;
        *)
            record_event curl unexpected "$url"
            return 2
            ;;
    esac
}

BUILD_ENV=main
BUILD_HOME="$build_home"
WARP_VERSION=${FAKE_WARP_VERSION:-2026.9.3+1036806790}
EXTERNAL_WARP_VERSION=${WARP_VERSION/+/-}
STAGE_SECONDS=60
for block in $fake_connect_blocks; do
    if [[ " ${FAKE_CONNECT_ON_RELEASE:-} " = *" $block "* ]]; then
        print -r -- "$block $WARP_VERSION"
    elif [[ " ${FAKE_CONNECT_NEWER:-} " = *" $block "* ]]; then
        print -r -- "$block 2099.1.1+1"
    else
        print -r -- "$block 2026.9.2+1036000000"
    fi
done > "$connect_versions_file"

# FAKE_HOLD is the release hold's text, there from the start or, with
# FAKE_HOLD_AT, that many seconds in (sleep).
if [[ -n "${FAKE_HOLD:-}" && -z "${FAKE_HOLD_AT:-}" ]]; then
    print -r -- "$FAKE_HOLD" > "$WARP_HOME/.release-hold"
fi

# Execute the exact source command used by run.sh. This catches entrypoint path
# regressions while every external rollout boundary remains a local fake.
eval "$rollout_source"
if [[ -n "${DEPLOYS:-}" ]]; then
    # service:percent[:preflight[:phase]] steps, in order
    for deploy in ${(s: :)DEPLOYS}; do
        warp_rollout_deploy "${(@s.:.)deploy}" || exit $?
    done
elif [[ -n "${FREEZE_GATE:-}" ]]; then
    # label:scope, as run.sh gates its Main migration
    epoch_freeze_gate "${FREEZE_GATE%%:*}" "${FREEZE_GATE#*:}" || exit $?
    record_event passed
elif [[ -n "${CONNECT_ONLY:-}" ]]; then
    # the rollout comes to connect at FAKE_CLOCK_START, with whatever the
    # gates remember of the services before it
    [[ -n "${FAKE_CONNECT_NOW_LEFTOVER:-}" ]] && : > "$WARP_HOME/connect-waves-now"
    # nobody asks to skip the wait, so it may step faster than in production
    [[ -n "${FAKE_CONNECT_NOW_AT:-}" ]] || CONNECT_WAVE_WAIT_POLL_SECONDS=300
    VALIDATOR_IDLE_GAVE_UP="${FAKE_GAVE_UP_BEFORE:-}"
    VALIDATOR_IDLE_UNUSABLE_SINCE="${FAKE_UNUSABLE_SINCE:-}"
    warp_rollout_connect || exit $?
elif [[ -n "${FINISH_CONNECT:-}" ]]; then
    # the script the hold message names, run as it prints it
    set -- "$WARP_VERSION"
    source "$build_home/all/finish-connect-rollout.zsh"
elif [[ -n "${BY_HAND:-}" ]]; then
    # a step of a release by hand, run as the owner's steps give it
    set -- "$WARP_VERSION" ${(s: :)BY_HAND}
    source "$build_home/all/deploy-by-hand.zsh"
elif [[ -n "${CONNECT_WAVE_READINGS:-}" ]]; then
    # block:clients:paced or unpaced:database primary CPU readings, in order
    connect_wave_list || exit $?
    for reading in ${(s: :)CONNECT_WAVE_READINGS}; do
        fields=("${(@s.:.)reading}")
        fake_connect_clients[$fields[1]]=$fields[2]
        FAKE_CONNECT_PACED=""
        [[ "$fields[3]" = paced ]] && FAKE_CONNECT_PACED="$fields[1]"
        FAKE_DB_CPU=$fields[4]
        connect_wave_check "$(validator_idle_now)" "$fields[1]"
        printf 'READING\t%s\t%s\n' "$connect_wave_state" "$connect_wave_reason"
    done
elif [[ -n "${SINGLE_SERVICE:-}" ]]; then
    warp_rollout_deploy "$SINGLE_SERVICE" "${SINGLE_PERCENT:-25}"
else
    warp_rollout
fi
`

// The fixture vault's Grafana admin password, and the basic credential the
// fake Grafana requires on curl's stdin.
const rolloutFixturePassword = "fixture-admin-password"

var rolloutFixtureAuth = base64.StdEncoding.EncodeToString([]byte("admin:" + rolloutFixturePassword))

type rolloutResult struct {
	exitCode int
	events   []string
	output   string
}

// Resolve files beside this test without depending on the invoking directory.
func rolloutRoot(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate rollout test")
	}
	if filepath.IsAbs(filename) {
		return filepath.Dir(filename)
	}
	// With -trimpath the caller names the import path. Go runs tests
	// in their package directory. Verify that directory before using it.
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Base(filename), "run.sh", "deploy-rollout.zsh"} {
		if info, err := os.Stat(filepath.Join(root, name)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("cannot locate rollout fixture %q beside this test", name)
		}
	}
	return root
}

// Extract the release entrypoint's source command so tests exercise its path,
// rather than bypassing it by sourcing deploy-rollout.zsh directly.
func rolloutSourceCommand(t *testing.T) string {
	t.Helper()
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`(?m)^[\t ]*source "[^"\n]*deploy-rollout\.zsh"[\t ]*$`)
	matches := pattern.FindAllString(string(runData), -1)
	if len(matches) != 1 {
		t.Fatalf("run.sh rollout source command count = %d, want 1", len(matches))
	}
	return strings.TrimSpace(matches[0])
}

// At most this many rollouts run at once, however many tests ask for one. A
// rollout starts hundreds of programs one after another, and the stalled-upload
// tests, which run in parallel too, have a limit by the clock.
var rolloutSlots = make(chan struct{}, 4)

// One run of the rollout that several tests read.
type sharedRollout struct {
	once   sync.Once
	result rolloutResult
	err    error
}

// The first caller runs it, and each caller gets a copy of its own to change. A
// run that could not be carried out fails every caller, not only the first: its
// empty result would read as a rollout that exited 0.
func (self *sharedRollout) get(run func() (rolloutResult, error)) (rolloutResult, error) {
	self.once.Do(func() {
		self.result, self.err = run()
	})
	result := self.result
	result.events = slices.Clone(self.result.events)
	return result, self.err
}

// The whole rollout without settings.
var plainRollout sharedRollout

// Execute the production source path and shell functions against deterministic
// fake boundaries. No command in this harness reaches a live Warp service.
// Without settings the run is the same for every test, so they share one.
func runRollout(t *testing.T, environment ...string) rolloutResult {
	t.Helper()
	tempDir := t.TempDir()
	buildHome := filepath.Dir(rolloutRoot(t))
	source := rolloutSourceCommand(t)
	run := func() (rolloutResult, error) {
		return executeRollout(tempDir, buildHome, source, environment...)
	}
	var result rolloutResult
	var err error
	if len(environment) == 0 {
		result, err = plainRollout.get(run)
	} else {
		result, err = run()
	}
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// Run the harness once in an empty directory, when one of the slots is free.
func executeRollout(tempDir string, buildHome string, source string, environment ...string) (rolloutResult, error) {
	rolloutSlots <- struct{}{}
	defer func() { <-rolloutSlots }()

	eventLog := filepath.Join(tempDir, "events")
	sampleCountFile := filepath.Join(tempDir, "sample-count")
	fakeHome := filepath.Join(tempDir, "home")
	if err := os.Mkdir(fakeHome, 0o700); err != nil {
		return rolloutResult{}, err
	}
	command := exec.Command(
		"zsh",
		"-c",
		rolloutHarness,
		"rollout-test",
		eventLog,
		sampleCountFile,
		buildHome,
		source,
		fakeHome,
	)
	command.Env = append(
		os.Environ(),
		"FAKE_PASSWORD="+rolloutFixturePassword,
		"FAKE_AUTH="+rolloutFixtureAuth,
	)
	command.Env = append(command.Env, environment...)
	output, err := command.CombinedOutput()
	exitCode := 0
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			return rolloutResult{}, err
		}
		exitCode = exitError.ExitCode()
	}

	eventData, readErr := os.ReadFile(eventLog)
	if readErr != nil {
		return rolloutResult{}, fmt.Errorf("read rollout events: %w; output=%s", readErr, output)
	}
	eventText := strings.TrimSuffix(string(eventData), "\n")
	events := []string{}
	if eventText != "" {
		events = strings.Split(eventText, "\n")
	}
	return rolloutResult{exitCode: exitCode, events: events, output: string(output)}, nil
}

// Tests share the rollout without settings, so what one does to its result must
// not reach another, and a run that failed must not pass for an empty one.
func TestSharedRolloutRunsOnceAndGivesEachTestItsOwnCopy(t *testing.T) {
	want := rolloutResult{exitCode: 3, events: []string{"first", "second"}, output: "output"}
	runs := 0
	var shared sharedRollout
	for range 3 {
		result, err := shared.get(func() (rolloutResult, error) {
			runs++
			return rolloutResult{exitCode: want.exitCode, events: slices.Clone(want.events), output: want.output}, nil
		})
		if err != nil || result.exitCode != want.exitCode || !slices.Equal(result.events, want.events) || result.output != want.output {
			t.Fatalf("a test was given %+v, %v; want %+v", result, err, want)
		}
		result.events[0] = "changed by a test"
	}
	if runs != 1 {
		t.Errorf("the shared rollout ran %d times, want once", runs)
	}

	failure := errors.New("the harness did not start")
	var failed sharedRollout
	for range 2 {
		if _, err := failed.get(func() (rolloutResult, error) { return rolloutResult{}, failure }); !errors.Is(err, failure) {
			t.Errorf("a test was given a run that failed with %v, want %v", err, failure)
		}
	}
}

// Format the fake process boundary exactly as the shell harness records it.
func deployEvent(service string, percent int, onlyOlder bool) string {
	event := fmt.Sprintf(
		"warpctl\tdeploy\tmain\t%s\t2026.9.3+1036806790\t--percent=%d\t--timeout\t0",
		service,
		percent,
	)
	if onlyOlder {
		event += "\t--only-older"
	}
	if rolloutInitializesUnset(service) {
		event += "\t--initialize-unset"
	}
	return event
}

// Format the success boundary paired with one successful deploy invocation.
func deployMessage(service string, percent int, onlyOlder bool) string {
	suffix := ""
	if onlyOlder {
		suffix = " (only older)"
	}
	if rolloutInitializesUnset(service) {
		if onlyOlder {
			suffix = " (only older; initialize unset)"
		} else {
			suffix = " (initialize unset)"
		}
	}
	return fmt.Sprintf(
		"message\tmain[%d%%] %s `2026.9.3-1036806790` deployed%s",
		percent,
		service,
		suffix,
	)
}

func rolloutInitializesUnset(service string) bool {
	switch service {
	case "mmm", "dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform", "smtpedge", "compute", "searchsigner", "feedback":
		return true
	default:
		return strings.HasPrefix(service, "dnssigner-")
	}
}

// §19.11's staged list as each wave deploys it, mmm first, so no lb routes the mmm sites before mmm runs,
// with the sidecar's services in its order and mxedge's platform listener after the router (QD-243), then compute and
// feedback, and proxy closing every wave.
var rolloutStagedServices = []string{"mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform", "compute", "feedback", "proxy"}

// The staged sidecar services whose SLO burn each wave reads first (D-OPS-9), in the wave's order.
var rolloutBurnGatedServices = []string{"dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform", "compute"}

// The services each release deploys once, at 100%: gossip, whose running versions cannot be sampled, smtpedge
// on its two sending hosts (D-OPS-11), and each edge host's dns signer, one host at a time in name order, with no NS
// edge named here (owner decision 809).
var rolloutSinglePassServices = []string{"gossip", "smtpedge", "dnssigner-edge-a", "dnssigner-edge-b"}

// The services each release deploys once, whole, at the head of the first wave: the search signer on its two hosts, so
// that no compute block, whose broker asks it to sign each web search, runs a release before the signer does.
var rolloutFirstPassServices = []string{"searchsigner"}

// The signers' services the harness's services.yml runs by default, in the order it lists them.
var rolloutConfigSigners = []string{"dnssigner-edge-b", "dnssigner-edge-a"}

// The rollout's first two events: the signers, then the optional services, read from services.yml before anything
// deploys.
const rolloutConfigServicesEvent = "warpctl\tls\tconfig-services\tmain"

// The single pass's sidecar services whose SLO burn the last wave reads with the staged ones (D-OPS-9).
var rolloutSinglePassBurnGatedServices = []string{"smtpedge"}

// The first pass's, whose burn the first wave reads with the staged ones.
var rolloutFirstPassBurnGatedServices = []string{"searchsigner"}

// Every sidecar service a wave gates: the names an override of the whole stop takes.
func rolloutAllBurnGatedServices() []string {
	return slices.Concat(rolloutBurnGatedServices, rolloutFirstPassBurnGatedServices, rolloutSinglePassBurnGatedServices)
}

// The validator-idle gate's two reads, as the fake boundaries record them.
const (
	gateRpcEvent     = "curl\trpc"
	gateGrafanaEvent = "curl\tgrafana"
)

// A single-service run's one promotion: the validator-idle gate's two reads
// and its report of the opening, then the deploy.
func gatedSingleDeploy(service string, percent int, onlyOlder bool) []string {
	return []string{
		gateRpcEvent,
		gateGrafanaEvent,
		fmt.Sprintf("message\tmain[%d%%] %s: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)", percent, service),
		deployEvent(service, percent, onlyOlder),
		deployMessage(service, percent, onlyOlder),
	}
}

// Assert the complete cumulative rollout order, zero convergence timeout on
// every deploy, every only-older boundary, proxy in every wave, and the single
// pass for gossip.
func TestRolloutUsesOnlyOlderOnlyForSampleableServicesAcrossEveryWave(t *testing.T) {
	t.Parallel()
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}

	// Every promotion but config-updater's first reads the validator-idle
	// gate, which the fixture validator opens at once; only the first opening
	// is reported.
	expected := []string{
		rolloutConfigServicesEvent,
		rolloutConfigServicesEvent,
		"warpctl\tls\tversions\tmain\t--sample",
		"message\tmain[0%] services: ```sample-1```",
		deployEvent("config-updater", 100, false),
		deployMessage("config-updater", 100, false),
		rolloutConfigLogEvent("is complete."),
		"message\tmain: config `2026.9.3-1036806790` is on all 3 hosts",
		gateRpcEvent,
		gateGrafanaEvent,
		"message\tmain[100%] grafana: SN25 validator idle: intent 26833 finalized, 42 min to the next boundary (head 9683512)",
		deployEvent("grafana", 100, true),
		deployMessage("grafana", 100, true),
	}
	for _, percent := range []int{25, 50, 75, 100} {
		// D-OPS-9: each wave reads the sidecar services' burn before it deploys
		for _, service := range rolloutBurnGatedServices {
			expected = append(expected, "check-burn\t--service="+service)
		}
		if percent == 25 {
			// the first wave deploys the first pass too, so it reads that pass's sidecar services
			for _, service := range rolloutFirstPassBurnGatedServices {
				expected = append(expected, "check-burn\t--service="+service)
			}
			for _, service := range rolloutFirstPassServices {
				expected = append(
					expected,
					gateRpcEvent,
					gateGrafanaEvent,
					deployEvent(service, 100, false),
					deployMessage(service, 100, false),
				)
			}
		}
		if percent == 100 {
			// the last wave deploys the single pass too, so it reads that pass's sidecar services
			for _, service := range rolloutSinglePassBurnGatedServices {
				expected = append(expected, "check-burn\t--service="+service)
			}
		}
		for _, service := range rolloutStagedServices {
			onlyOlder := service != "lb" && service != "proxy"
			expected = append(
				expected,
				gateRpcEvent,
				gateGrafanaEvent,
				deployEvent(service, percent, onlyOlder),
				deployMessage(service, percent, onlyOlder),
			)
		}
		if percent == 100 {
			// with no zone held, no signer waits on the stop rule; each single
			// pass promotion reads the validator-idle gate first
			for _, service := range rolloutSinglePassServices {
				expected = append(
					expected,
					gateRpcEvent,
					gateGrafanaEvent,
					deployEvent(service, 100, false),
					deployMessage(service, 100, false),
				)
			}
		}
		sampleIndex := percent/25 + 1
		expected = append(
			expected,
			"warpctl\tls\tversions\tmain\t--sample",
			fmt.Sprintf("message\tmain[%d%%] services: ```sample-%d```", percent, sampleIndex),
		)
		if percent < 100 {
			expected = append(expected, "sleep\t60")
		}
	}

	if strings.Join(result.events, "\n") != strings.Join(expected, "\n") {
		t.Fatalf(
			"rollout events differ\ngot:\n%s\nwant:\n%s",
			strings.Join(result.events, "\n"),
			strings.Join(expected, "\n"),
		)
	}
}

// The read of the hosts' log lines that say version's config is complete, or failed.
func rolloutConfigLogEvent(outcome string) string {
	return "warpctl\tlogs\tmain\tconfig-updater\t--query=Config version 2026.9.3+1036806790 " + outcome + "\t--since=72h"
}

// The rollout's messages about the config, without their "message" word.
func rolloutConfigMessages(result rolloutResult) []string {
	messages := []string{}
	for _, event := range result.events {
		if text, ok := strings.CutPrefix(event, "message\t"); ok && strings.Contains(text, "main: config") {
			messages = append(messages, text)
		}
	}
	return messages
}

// A rollout that ends at grafana, the first promotion after the config, whose refusal here spares the test the waves.
// Its events up to there are all that the wait for the config makes.
func runRolloutToGrafana(t *testing.T, environment ...string) rolloutResult {
	t.Helper()
	result := runRollout(t, append(environment, "FAIL_SERVICE=grafana", "FAIL_PERCENT=100", "FAIL_CODE=37")...)
	if last := len(result.events) - 1; result.exitCode != 37 || last < 0 || result.events[last] != deployEvent("grafana", 100, true) {
		t.Fatalf("rollout exit = %d, want 37 at grafana's promotion; events:\n%s\noutput=%s", result.exitCode, strings.Join(result.events, "\n"), result.output)
	}
	return result
}

// No service is promoted before every host has said that it has the release's config. A block that starts sooner
// restarts once more when the config arrives, past the validator-idle gate and the epoch freeze (decision 1298).
func TestRolloutWaitsForTheConfigOnEveryHost(t *testing.T) {
	result := runRolloutToGrafana(t, "CONFIG_COMPLETE=edge-a:0 edge-b:30 edge-c:130")
	messages := rolloutConfigMessages(result)
	want := []string{
		"main: config `2026.9.3-1036806790`: waiting for 2 of 3 hosts before the first wave",
		"main: config `2026.9.3-1036806790` is on all 3 hosts after 3 min",
	}
	if !slices.Equal(messages, want) {
		t.Errorf("messages:\n%s\nwant:\n%s", strings.Join(messages, "\n"), strings.Join(want, "\n"))
	}
	waits := 0
	for _, event := range result.events {
		if event == "sleep\t20" {
			waits++
		}
	}
	if waits != 7 {
		t.Errorf("%d waits of 20 s before the first promotion, want 7 for the host that needs 130 s", waits)
	}
	if !strings.Contains(result.output, "still waiting (0 min) for edge-c") {
		t.Errorf("the build's log does not name the host that is waited for:\n%s", result.output)
	}
}

// What a host can do other than say yes: each case ends, names the host, and lets the rollout go on to grafana.
func TestRolloutNamesTheHostsWithoutTheConfig(t *testing.T) {
	const missing = " min. The rollout goes on: a service there starts with the config before it, and restarts once if this one still arrives."
	waiting := func(count int) string {
		return fmt.Sprintf("main: config `2026.9.3-1036806790`: waiting for %d of 3 hosts before the first wave", count)
	}
	const failed = "warning: main: config `2026.9.3-1036806790` is not on edge-b: Config version 2026.9.3+1036806790 failed: no space left on device"
	tests := []struct {
		name        string
		environment []string
		waits       int
		messages    []string
	}{
		{
			name:        "a host that says nothing, as one that can't pull the image",
			environment: []string{"CONFIG_COMPLETE=edge-a:0 edge-b:0"},
			waits:       90,
			messages:    []string{waiting(1), "warning: main: config `2026.9.3-1036806790` is missing on edge-c after 30" + missing},
		},
		{
			name:        "a host that failed isn't waited for",
			environment: []string{"CONFIG_COMPLETE=edge-a:0 edge-c:0", "CONFIG_FAILED=edge-b:0"},
			waits:       0,
			messages:    []string{failed, "warning: main: config `2026.9.3-1036806790` is missing on edge-b after 0" + missing},
		},
		{
			name:        "the others still are, and the failure is said once",
			environment: []string{"CONFIG_COMPLETE=edge-a:0 edge-c:50", "CONFIG_FAILED=edge-b:0"},
			waits:       3,
			messages:    []string{failed, waiting(1), "warning: main: config `2026.9.3-1036806790` is missing on edge-b after 1" + missing},
		},
		{
			name:        "a host that failed and then has it",
			environment: []string{"CONFIG_COMPLETE=edge-a:0 edge-b:40 edge-c:50", "CONFIG_FAILED=edge-b:0"},
			waits:       3,
			messages:    []string{failed, waiting(1), "main: config `2026.9.3-1036806790` is on all 3 hosts after 1 min"},
		},
		{
			name:        "another version's line doesn't count",
			environment: []string{"CONFIG_LOG_VERSION=2026.9.3+103680679"},
			waits:       90,
			messages:    []string{waiting(3), "warning: main: config `2026.9.3-1036806790` is missing on edge-a, edge-b, edge-c after 30" + missing},
		},
		{
			name:        "a log that can't be read",
			environment: []string{"CONFIG_LOG=fail"},
			waits:       90,
			messages: []string{waiting(3), "warning: main: config `2026.9.3-1036806790` is missing on edge-a, edge-b, edge-c after 30 min (the hosts' log is unreadable)" +
				strings.TrimPrefix(missing, " min")},
		},
		{
			name:        "a promotion that names no host",
			environment: []string{"CONFIG_HOSTS="},
			waits:       0,
			messages:    []string{"warning: main: config `2026.9.3-1036806790`: warpctl named no host for it, so the rollout goes on without knowing whether the hosts have it"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := runRolloutToGrafana(t, test.environment...)
			messages := rolloutConfigMessages(result)
			if !slices.Equal(messages, test.messages) {
				t.Errorf("messages:\n%s\nwant:\n%s", strings.Join(messages, "\n"), strings.Join(test.messages, "\n"))
			}
			waits := 0
			for _, event := range result.events {
				if event == "sleep\t20" {
					waits++
				}
			}
			if waits != test.waits {
				t.Errorf("%d waits of 20 s, want %d", waits, test.waits)
			}
		})
	}
}

// Prove observed and mid-wave deploy failures preserve their code and stop at
// the failed command, before its success message or the next service.
func TestRolloutDeployFailureStopsImmediately(t *testing.T) {
	t.Parallel()
	tests := []struct {
		service  string
		percent  int
		exitCode int
	}{
		{service: "config-updater", percent: 100, exitCode: 37},
		{service: "mmm", percent: 25, exitCode: 43},
		{service: "lb", percent: 50, exitCode: 38},
		{service: "proxy", percent: 25, exitCode: 44},
		{service: "proxy", percent: 100, exitCode: 39},
		{service: "gossip", percent: 100, exitCode: 40},
	}
	for _, test := range tests {
		result := runRollout(
			t,
			"FAIL_SERVICE="+test.service,
			fmt.Sprintf("FAIL_PERCENT=%d", test.percent),
			fmt.Sprintf("FAIL_CODE=%d", test.exitCode),
		)
		if result.exitCode != test.exitCode {
			t.Errorf(
				"%s %d%% failure exit = %d, want %d; output=%s",
				test.service,
				test.percent,
				result.exitCode,
				test.exitCode,
				result.output,
			)
			continue
		}
		expectedLast := deployEvent(test.service, test.percent, test.service == "mmm")
		if len(result.events) == 0 {
			t.Errorf("%s %d%% failure recorded no events", test.service, test.percent)
			continue
		}
		if result.events[len(result.events)-1] != expectedLast {
			t.Errorf(
				"%s %d%% failure last event = %q, want %q; all=%v",
				test.service,
				test.percent,
				result.events[len(result.events)-1],
				expectedLast,
				result.events,
			)
		}
	}
}

// Proxy rolls in the cumulative 25/50/75/100% waves (owner, 2026-12-09):
// restarting every proxy block in one pass made their clients reconnect
// together and slowed the api. Each wave promotes proxy last, behind the
// validator-idle gate, and the wave's sample and stage wait separate it from
// the next proxy wave. Gossip stays one pass at 100%.
func TestRolloutStagesProxyWithStageWaitsBetweenWaves(t *testing.T) {
	t.Parallel()
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d, want 0; output=%s", result.exitCode, result.output)
	}
	proxyAt := []int{}
	gossipAt := []int{}
	for index, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tproxy\t") {
			proxyAt = append(proxyAt, index)
		}
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tgossip\t") {
			gossipAt = append(gossipAt, index)
		}
	}
	percents := []int{25, 50, 75, 100}
	if len(proxyAt) != len(percents) {
		t.Fatalf("proxy promotions = %d, want one per wave at %v; events:\n%s", len(proxyAt), percents, strings.Join(result.events, "\n"))
	}
	for wave, index := range proxyAt {
		percent := percents[wave]
		if result.events[index] != deployEvent("proxy", percent, false) {
			t.Fatalf("proxy wave %d = %q, want %q", wave+1, result.events[index], deployEvent("proxy", percent, false))
		}
		if index < 2 || result.events[index-2] != gateRpcEvent || result.events[index-1] != gateGrafanaEvent {
			t.Fatalf("proxy %d%% promoted without the validator-idle gate", percent)
		}
		var after []string
		if percent < 100 {
			// proxy closes its wave: the wave's sample and stage wait follow
			after = []string{
				deployMessage("proxy", percent, false),
				"warpctl\tls\tversions\tmain\t--sample",
				fmt.Sprintf("message\tmain[%d%%] services: ```sample-%d```", percent, percent/25+1),
				"sleep\t60",
			}
		} else {
			// then the single pass, gossip first, each promotion behind the
			// gate, and the last wave's sample
			after = []string{deployMessage("proxy", 100, false)}
			for _, service := range rolloutSinglePassServices {
				after = append(
					after,
					gateRpcEvent,
					gateGrafanaEvent,
					deployEvent(service, 100, false),
					deployMessage(service, 100, false),
				)
			}
			after = append(after, "warpctl\tls\tversions\tmain\t--sample")
		}
		end := index + 1 + len(after)
		if end > len(result.events) || strings.Join(result.events[index+1:end], "\n") != strings.Join(after, "\n") {
			t.Fatalf("after proxy %d%%:\n%s\nwant:\n%s", percent, strings.Join(result.events[index+1:min(end, len(result.events))], "\n"), strings.Join(after, "\n"))
		}
	}
	if len(gossipAt) != 1 || result.events[gossipAt[0]] != deployEvent("gossip", 100, false) || gossipAt[0] < proxyAt[len(proxyAt)-1] {
		t.Fatalf("gossip promotions at %v, want one at 100%% after proxy's last wave", gossipAt)
	}
}

// A release from PROXY_BY_HAND_FROM on rolls every service but the hosted
// proxies, which are rolled by hand after it, and says so once. The release right
// before it, and one whose version names no date, roll them in every wave.
func TestRolloutLeavesProxyToTheHandRollFromItsDateOn(t *testing.T) {
	const notice = "message\tmain proxy: left out on purpose, its groups stay on the version they run; it is rolled by hand after this release, one group at a time"
	for _, test := range []struct {
		version string
		byHand  bool
	}{
		{version: "2026.12.31+1139400000", byHand: false},
		{version: "2027.1.1+1140200000", byHand: true},
		{version: "2027.2.14+1178900000", byHand: true},
		{version: "test", byHand: false},
	} {
		result := runRollout(t, "FAKE_WARP_VERSION="+test.version)
		if result.exitCode != 0 {
			t.Fatalf("%s: rollout exit = %d, want 0; output=%s", test.version, result.exitCode, result.output)
		}
		promotions := map[string]int{}
		notices := 0
		for _, event := range result.events {
			if fields := strings.Split(event, "\t"); len(fields) > 3 && fields[0] == "warpctl" && fields[1] == "deploy" {
				promotions[fields[3]] += 1
			}
			if event == notice {
				notices += 1
			}
		}
		wantProxy, wantNotices := 4, 0
		if test.byHand {
			wantProxy, wantNotices = 0, 1
		}
		if promotions["proxy"] != wantProxy || notices != wantNotices {
			t.Errorf("%s: proxy promotions = %d and notices = %d, want %d and %d", test.version, promotions["proxy"], notices, wantProxy, wantNotices)
		}
		for _, service := range []string{"mmm", "lb", "taskworker", "api", "web", "app", "mcp"} {
			if promotions[service] != 4 {
				t.Errorf("%s: %s promotions = %d, want one per wave", test.version, service, promotions[service])
			}
		}
		if promotions["gossip"] != 1 || promotions["config-updater"] != 1 || promotions["grafana"] != 1 || promotions["connect"] == 0 {
			t.Errorf("%s: promotions = %v, want gossip, config-updater and grafana once, and connect", test.version, promotions)
		}
	}
}

// Pin the gossip image to its versioned Server Makefile before the canonical
// rollout is entered. The Server repository separately tests that the Makefile
// produces the binary copied by its Dockerfile.
func TestRunBuildsGossipContainerBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}

	buildBlock := "(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/gossip/Makefile)\nerror_trap 'warpctl build gossip'"
	buildAt := strings.Index(runSource, buildBlock)
	if buildAt < 0 {
		t.Fatal("run.sh is missing the checked gossip image build")
	}
	if buildAt > rolloutAt {
		t.Fatal("run.sh builds gossip after deployment starts")
	}
}

// The manager Makefile is intentionally named after its source directory,
// while the deployment configuration calls that service `app`.  Keep the
// versioned image alias explicit and before rollout so app can never be
// promoted from a nonexistent repository tag.
func TestRunPublishesManagerImageUnderAppServiceNameBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}

	managerBuild := `(cd $BUILD_HOME && GOWORK="$nginx_image_work" warpctl build $BUILD_ENV web/manager/Makefile)`
	alias := `(cd $BUILD_HOME && warpctl import $BUILD_ENV "bringyour/${BUILD_ENV}-manager:${EXTERNAL_WARP_VERSION}" --service_name=app)`
	managerBuildAt := strings.Index(runSource, managerBuild)
	aliasAt := strings.Index(runSource, alias)
	if managerBuildAt < 0 || aliasAt < 0 {
		t.Fatalf("run.sh is missing manager build or app image alias")
	}
	if aliasAt <= managerBuildAt {
		t.Fatal("run.sh aliases the app image before building manager")
	}
	if aliasAt > rolloutAt {
		t.Fatal("run.sh aliases the app image after rollout starts")
	}
}

// The signers' one image is built, and published under each dnssigner-<host> service the env's services.yml runs,
// as warpctl ls config-services lists them, each import checkpointed under its own name, after the build and before
// the rollout starts, so no signer can be promoted from a tag nothing published; the bare name dnssigner, which no
// rollout class names, is never deployed from it. The dnsedge image and its two NS services are gone.
func TestRunPublishesTheSignerImageUnderEachSignerServiceBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	if rolloutAt < 0 {
		t.Fatal("run.sh does not enter the canonical rollout")
	}
	for _, service := range []string{"dns", "dnssigner"} {
		build := fmt.Sprintf("(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/%s/Makefile)\nerror_trap 'warpctl build %s'", service, service)
		buildAt := strings.Index(runSource, build)
		if buildAt < 0 || rolloutAt < buildAt {
			t.Fatalf("run.sh does not build the %s image before the rollout", service)
		}
	}
	signerBuildAt := strings.Index(runSource, "warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/dnssigner/Makefile")
	loop := "dns_signer_config_services=\"$(cd $BUILD_HOME && warpctl ls config-services $BUILD_ENV)\"\n" +
		"error_trap 'list the dns signers in services.yml'\n" +
		"for dns_signer_service in ${(f)dns_signer_config_services}; do\n" +
		"[[ \"$dns_signer_service\" == dnssigner-?* ]] || continue\n" +
		"if release_build \"image-$dns_signer_service\" \"$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-$dns_signer_service.json\"; then\n"
	loopAt := strings.Index(runSource, loop)
	alias := `(cd $BUILD_HOME && warpctl import $BUILD_ENV "bringyour/${BUILD_ENV}-dnssigner:${EXTERNAL_WARP_VERSION}" --service_name="$dns_signer_service")`
	aliasAt := strings.Index(runSource, alias)
	if loopAt < 0 || aliasAt < 0 {
		t.Fatalf("run.sh does not import the signer image under each signer service services.yml runs")
	}
	if loopAt < signerBuildAt || aliasAt < loopAt || rolloutAt < aliasAt {
		t.Errorf("run.sh imports the signers' image before it is built or after the rollout starts")
	}
	if !strings.Contains(runSource[aliasAt:], `release_image_receipt "$dns_signer_service"`) {
		t.Error("run.sh keeps no receipt of each signer's image")
	}
	services := rolloutImageServices(t)
	for _, service := range []string{"dns", "dnssigner-edge-a"} {
		if !slices.Contains(services, service) {
			t.Errorf("the images run.sh publishes leave out %s: %q", service, services)
		}
	}
	for _, retired := range []string{"dnssigner", "dnsedge", "dnsedge-1", "dnsedge-2"} {
		if slices.Contains(services, retired) {
			t.Errorf("%s counts as a service: %q", retired, services)
		}
	}
	if strings.Contains(runSource, "cli/dnsedge/") || strings.Contains(runSource, "-dnsedge:") {
		t.Error("run.sh still builds or imports the dnsedge image")
	}
}

// Keep new rollout services fail closed until their observation capability is
// classified explicitly.
func TestRolloutRejectsUnknownServiceBeforeWarpctl(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "SINGLE_SERVICE=unknown-service", "SINGLE_PERCENT=25")
	if result.exitCode != 64 {
		t.Fatalf("unknown service exit = %d, want 64; output=%s", result.exitCode, result.output)
	}
	if len(result.events) != 0 {
		t.Fatalf("unknown service reached an external boundary: %v", result.events)
	}
	if !strings.Contains(result.output, "Unknown rollout service classification: unknown-service") {
		t.Fatalf("unknown service diagnostic missing: %q", result.output)
	}
}

// Alt was retired on 2026-11-20: server/LBALT.md D14 made the alt.* names DNS
// aliases of the lb, and production services.yml has no alt blocks, so any
// Warpctl deploy or preflight of alt fails with "No matching blocks." Keep it
// out of the release: the rollout rejects it as unclassified before Warpctl,
// and run.sh builds no image for it.
func TestReleaseOmitsRetiredAltService(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "SINGLE_SERVICE=alt", "SINGLE_PERCENT=100")
	if result.exitCode != 64 {
		t.Fatalf("alt rollout exit = %d, want 64; output=%s", result.exitCode, result.output)
	}
	if len(result.events) != 0 {
		t.Fatalf("alt rollout reached an external boundary: %v", result.events)
	}

	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, retired := range []string{"/cli/alt/", "image-alt", "release_image_receipt alt"} {
		if strings.Contains(string(runData), retired) {
			t.Errorf("run.sh still builds the retired alt image: %q", retired)
		}
	}
}

// Prove a failed post-wave observation cannot be labeled successful or allow
// the next wait and deployment wave to start.
func TestRolloutStatusSampleFailureStopsBeforeNextWave(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "FAIL_SAMPLE_INDEX=3", "FAIL_CODE=41")
	if result.exitCode != 41 {
		t.Fatalf("status failure exit = %d, want 41; output=%s", result.exitCode, result.output)
	}

	sampleEvent := "warpctl\tls\tversions\tmain\t--sample"
	sampleCount := 0
	sleepCount := 0
	for _, event := range result.events {
		if event == sampleEvent {
			sampleCount++
		}
		if event == "sleep\t60" {
			sleepCount++
		}
		if strings.HasPrefix(event, "message\tmain[50%] services:") {
			t.Errorf("failed 50%% sample emitted success message %q", event)
		}
		if event == deployEvent("lb", 75, false) {
			t.Errorf("failed 50%% sample advanced into the 75%% wave")
		}
	}
	if sampleCount != 3 || sleepCount != 1 {
		t.Fatalf("failed sample boundaries: samples=%d sleeps=%d, want 3 and 1; events=%v", sampleCount, sleepCount, result.events)
	}
	if result.events[len(result.events)-1] != sampleEvent {
		t.Fatalf("status failure last event = %q, want %q", result.events[len(result.events)-1], sampleEvent)
	}
}

// Pin the release entrypoint to the tested implementation, with immediate
// checks for both loading and invoking it.
func TestRunUsesCanonicalRolloutContract(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	if strings.Contains(runSource, "warpctl deploy") {
		t.Fatal("run.sh contains a deploy outside the canonical rollout wrapper")
	}
	required := `source "$BUILD_HOME/all/deploy-rollout.zsh"
    error_trap 'load warp service rollout'
    warp_rollout
    error_trap 'warp service rollout'`
	if !strings.Contains(runSource, required) {
		t.Fatal("run.sh does not source, invoke, and immediately check the canonical rollout")
	}
}

// Pin assignment before export so zsh preserves a failed Warpctl substitution
// for the immediately following error trap.
func TestRunPreservesWarpVersionLookupFailures(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	for _, masked := range []string{
		"export WARP_VERSION_BASE=`warpctl ls version`",
		"export WARP_VERSION_CODE=`warpctl ls version-code`",
		"export WARP_VERSION_BASE=$(warpctl ls version)",
		"export WARP_VERSION_CODE=$(warpctl ls version-code)",
	} {
		if strings.Contains(runSource, masked) {
			t.Errorf("run.sh masks Warpctl failure with %q", masked)
		}
	}
	for _, required := range []string{
		"WARP_VERSION_BASE=$(warpctl ls version)\nerror_trap 'warpctl version'\nexport WARP_VERSION_BASE",
		"WARP_VERSION_CODE=$(warpctl ls version-code)\nerror_trap 'warpctl version code'\nexport WARP_VERSION_CODE",
	} {
		if !strings.Contains(runSource, required) {
			t.Errorf("run.sh lacks checked Warp version lookup %q", required)
		}
	}
}

// §19.11's classes, ahead of each service's image, so landing an image cannot mean choosing one.
// mxedge's platform listener is staged as mxedge is (QD-243).
func TestRolloutClassesSidecarServices(t *testing.T) {
	t.Parallel()
	for _, service := range []string{"evs", "gkm", "sockets", "dns", "tlsedge", "mxedge", "mxedge-platform", "compute", "feedback"} {
		result := runRollout(t, "SINGLE_SERVICE="+service)
		if want := gatedSingleDeploy(service, 25, true); result.exitCode != 0 || !slices.Equal(result.events, want) {
			t.Errorf("%s exit = %d, events = %q, want %q; output=%s", service, result.exitCode, result.events, want, result.output)
		}
	}
	result := runRollout(t, "SINGLE_SERVICE=smtpedge", "SINGLE_PERCENT=100")
	if want := gatedSingleDeploy("smtpedge", 100, false); result.exitCode != 0 || !slices.Equal(result.events, want) {
		t.Errorf("smtpedge exit = %d, events = %q, want %q; output=%s", result.exitCode, result.events, want, result.output)
	}
}

// Each signer deploys its one host in one pass (owner decision 809). An NS edge's signer, one DNS_NS_SIGNERS names,
// waits on Q-OPS-5's stop rule while the release holds the zone (DNSEDGE_ROLLOUT=1): with nothing to read the canary
// and serials, a check that fails, or evidence that is not connect's at the release, it stops with nothing deployed;
// a passing check, or an operator's override by name, deploys it. A signer of an edge holding no NS, and every signer
// while the zone is not held, deploys with no check.
func TestRolloutDeploysEachSignerInOnePassAndHoldsTheNsEdgesOnTheStopRule(t *testing.T) {
	t.Parallel()
	for _, unheld := range [][]string{
		{"SINGLE_SERVICE=dnssigner-edge-a", "DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-b", "DNS_ROLLOUT_CHECK="},
		{"SINGLE_SERVICE=dnssigner-edge-b", "DNS_NS_SIGNERS=dnssigner-edge-b", "DNS_ROLLOUT_CHECK="},
	} {
		result := runRollout(t, append(unheld, "SINGLE_PERCENT=100")...)
		if want := gatedSingleDeploy(unheldService(unheld), 100, false); result.exitCode != 0 || !slices.Equal(result.events, want) {
			t.Errorf("%q: exit = %d, events = %q, want %q; output=%s", unheld, result.exitCode, result.events, want, result.output)
		}
	}
	held := []string{"SINGLE_SERVICE=dnssigner-edge-b", "SINGLE_PERCENT=100", "DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-a dnssigner-edge-b"}
	for _, stopped := range [][]string{{"DNS_ROLLOUT_CHECK="}, {"DNS_ROLLOUT_CHECK=false"}, {"DNS_ROLLOUT_CHECK=true"}, {"DNS_ROLLOUT_CHECK=dns_legacy_status_receipt"}, {"DNS_ROLLOUT_CHECK=dns_rollout_receipt", "DNS_REPORTED_VERSION=old"}} {
		result := runRollout(t, append(slices.Clone(held), stopped...)...)
		if result.exitCode != 65 || slices.Contains(result.events, deployEvent("dnssigner-edge-b", 100, false)) {
			t.Errorf("an NS edge's signer with %q: exit = %d, events = %q, want 65 and nothing deployed", stopped, result.exitCode, result.events)
		}
	}
	for _, clean := range []string{"DNS_ROLLOUT_CHECK=dns_rollout_receipt", "ROLLOUT_STOP_OVERRIDE=dnssigner-edge-b"} {
		result := runRollout(t, append(slices.Clone(held), clean)...)
		if want := gatedSingleDeploy("dnssigner-edge-b", 100, false); result.exitCode != 0 || !slices.Equal(result.events, want) {
			t.Errorf("an NS edge's signer with %s: exit = %d, events = %q, want %q; output=%s", clean, result.exitCode, result.events, want, result.output)
		}
	}
}

// The service a single run deploys.
func unheldService(environment []string) string {
	for _, variable := range environment {
		if service, ok := strings.CutPrefix(variable, "SINGLE_SERVICE="); ok {
			return service
		}
	}
	return ""
}

// A class this function cannot honor fails closed. The bare names dnssigner and dnsedge name no service, since
// each signer is a service of its own, dnssigner-<host>, and dnsedge runs in connect's blocks; the retired dnsedge-1
// and dnsedge-2 are no service either.
func TestRolloutRefusesAServiceWithoutAClass(t *testing.T) {
	t.Parallel()
	for _, service := range []string{"dnssigner", "dnsedge", "dnsedge-1", "dnsedge-2", "not-a-service"} {
		result := runRollout(t, "SINGLE_SERVICE="+service)
		if result.exitCode != 64 || len(result.events) != 0 {
			t.Errorf("%s exit = %d, events = %q, want 64 and nothing deployed", service, result.exitCode, result.events)
		}
		if !strings.Contains(result.output, "Unknown rollout service classification: "+service) {
			t.Errorf("%s output = %q", service, result.output)
		}
	}
}

// The services run.sh publishes images for, by the name warpctl deploys. An image run.sh imports under
// other service names is deployed under those alone: web/manager's as app
// (TestRunPublishesManagerImageUnderAppServiceNameBeforeRollout), and dnssigner's as each dnssigner-<host> service
// services.yml runs, which stand here as the harness's signers
// (TestRunPublishesTheSignerImageUnderEachSignerServiceBeforeRollout).
func rolloutImageServices(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	imported := map[string][]string{}
	for _, match := range regexp.MustCompile(`(?m)^[^#\n]*warpctl import \$BUILD_ENV "bringyour/\$\{BUILD_ENV\}-([^:"]+):\$\{EXTERNAL_WARP_VERSION\}" --service_name=([^ )\n]+)`).FindAllStringSubmatch(string(data), -1) {
		if match[2] == `"$dns_signer_service"` {
			// imported under each signer services.yml runs
			imported[match[1]] = append(imported[match[1]], slices.Sorted(slices.Values(rolloutConfigSigners))...)
			continue
		}
		imported[match[1]] = append(imported[match[1]], match[2])
	}
	services := []string{}
	for _, match := range regexp.MustCompile(`(?m)^[^#\n]*warpctl build \$BUILD_ENV [^ ]*/([^/ ]+)/Makefile`).FindAllStringSubmatch(string(data), -1) {
		if names, ok := imported[match[1]]; ok {
			services = append(services, names...)
		} else {
			services = append(services, match[1])
		}
	}
	if len(services) == 0 {
		t.Fatal("run.sh builds no images, so this test reads nothing")
	}
	return services
}

// An image with no class would exit 64 in the middle of a production rollout, after every build
// has passed. This stops it at the change that adds the image.
func TestEveryImageRunShBuildsHasARolloutClass(t *testing.T) {
	t.Parallel()
	for _, service := range rolloutImageServices(t) {
		// an NS edge's signer's stop rule reads clean here, so the run shows its class alone
		if result := runRollout(t, "SINGLE_SERVICE="+service, "DNS_ROLLOUT_CHECK=dns_rollout_receipt"); result.exitCode != 0 {
			t.Errorf("%s has an image and no class: exit %d; output=%s", service, result.exitCode, result.output)
		}
	}
}

// A service named in a wave with no image fails every release at that service, so a class landing
// early must not bring its name into the lists with it.
func TestRolloutDeploysOnlyServicesWithImages(t *testing.T) {
	t.Parallel()
	images := rolloutImageServices(t)
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, event := range result.events {
		fields := strings.Split(event, "\t")
		if len(fields) > 3 && fields[0] == "warpctl" && fields[1] == "deploy" && !slices.Contains(images, fields[3]) {
			t.Errorf("the rollout deploys %s, and run.sh builds no image for it", fields[3])
		}
	}
}

// §19.11's staged list, which each sidecar service joins with its image and block (plan-OPS-small-readings
// #12): the services each wave deploys keep that list's order, and with every block of §19.11's list landed,
// the waves deploy the list whole, mxedge's platform listener after the router (QD-243).
func TestRolloutStagesServicesInTheDesignOrder(t *testing.T) {
	t.Parallel()
	designOrder := []string{"mmm", "lb", "taskworker", "api", "connect", "web", "app", "mcp", "dns", "gkm", "evs", "sockets", "tlsedge", "mxedge", "mxedge-platform", "compute", "feedback"}
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, percent := range []int{25, 50, 75, 100} {
		wave := []string{}
		for _, event := range result.events {
			fields := strings.Split(event, "\t")
			if len(fields) > 5 && fields[1] == "deploy" && fields[5] == fmt.Sprintf("--percent=%d", percent) && slices.Contains(designOrder, fields[3]) {
				wave = append(wave, fields[3])
			}
		}
		next := 0
		for _, service := range wave {
			index := slices.Index(designOrder, service)
			if index < next {
				t.Errorf("the %d%% wave deploys %q, out of §19.11's order %q", percent, wave, designOrder)
				break
			}
			next = index + 1
		}
		if !slices.Equal(wave, designOrder) {
			t.Errorf("the %d%% wave deploys %q, want §19.11's whole list %q", percent, wave, designOrder)
		}
	}
}

// A full release deploys the signers once, at its end, one host at a time: the edges holding no NS first, in name
// order, then the NS edges' in DNS_NS_SIGNERS's order, each after the stop rule reads clean while the zone is held;
// a check that fails before an NS edge's signer stops the release there, everything before it deployed.
func TestRolloutDeploysTheSignersLastAndTheNsEdgesAfterTheStopRule(t *testing.T) {
	t.Parallel()
	held := []string{"DNSEDGE_ROLLOUT=1", "CONFIG_SERVICES=api connect dnssigner-edge-d dnssigner-edge-b dns dnssigner-edge-a dnssigner-edge-c", "DNS_NS_SIGNERS=dnssigner-edge-c dnssigner-edge-a"}
	result := runRollout(t, held...)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	signers := []string{}
	checks := 0
	lastWaveCheck := -1
	for index, event := range result.events {
		fields := strings.Split(event, "\t")
		if fields[0] == "dns-check" {
			checks++
			if want := "dns-check\t--service=connect\t--expected-version=2026.9.3+1036806790"; event != want {
				t.Errorf("the stop rule ran as %q, want %q", event, want)
			}
			lastWaveCheck = index
		}
		if len(fields) > 3 && fields[0] == "warpctl" && fields[1] == "deploy" && strings.HasPrefix(fields[3], "dnssigner-") {
			signers = append(signers, fields[3])
			ns := fields[3] == "dnssigner-edge-c" || fields[3] == "dnssigner-edge-a"
			// the last thing before the promotion, after the validator-idle gate, which can wait long
			if ns != (lastWaveCheck == index-1) {
				t.Errorf("%s deploys at %d, the stop rule last read at %d", fields[3], index, lastWaveCheck)
			}
		}
	}
	if want := []string{"dnssigner-edge-b", "dnssigner-edge-d", "dnssigner-edge-c", "dnssigner-edge-a"}; !slices.Equal(signers, want) {
		t.Errorf("the signers deploy in the order %q, want %q", signers, want)
	}
	// three connect waves after the first, then the two NS edges' signers
	if checks != 5 {
		t.Errorf("the stop rule read %d times, want 5", checks)
	}
	// the check before the second NS edge's signer fails: the first stands, the second waits
	stopped := runRollout(t, append(slices.Clone(held), "DNS_CHECK_AT=5")...)
	if stopped.exitCode != 65 || !slices.Contains(stopped.events, deployEvent("dnssigner-edge-c", 100, false)) || slices.Contains(stopped.events, deployEvent("dnssigner-edge-a", 100, false)) {
		t.Errorf("a failed check before the second NS edge's signer: exit = %d, events %q", stopped.exitCode, stopped.events)
	}
	for _, event := range stopped.events {
		if strings.HasPrefix(event, "message\tmain[100%] services:") {
			t.Errorf("the release went on past the stop: %s", event)
		}
	}
}

// Every connect wave holds on Q-OPS-5's stop rule while the release holds the zone (owner decision 810; QD-1458's
// twelfth answer): before the first wave the canary alone, connect's whole check, through SLO_BURN_CHECK, since no
// block is at the release yet; before each later wave the release's blocks serving clean, through DNS_ROLLOUT_CHECK.
// A hold stops its wave before any of it deploys, the waves before it standing; an override by name passes it; and
// with the zone not held no connect wave reads either.
func TestRolloutHoldsEveryConnectWaveWhileTheZoneIsHeld(t *testing.T) {
	t.Parallel()
	held := []string{"DNSEDGE_ROLLOUT=1", "DNS_NS_SIGNERS=dnssigner-edge-b"}
	result := runRollout(t, held...)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	firstWave := slices.Index(result.events, deployEvent("mmm", 25, true))
	connectCanary := slices.Index(result.events, "check-burn\t--service=connect")
	if connectCanary < 0 || firstWave < connectCanary {
		t.Errorf("the first wave deploys at %d, connect's canary is read at %d", firstWave, connectCanary)
	}
	for _, percent := range []int{50, 75, 100} {
		waveAt := slices.Index(result.events, deployEvent("mmm", percent, true))
		previousConnect := slices.Index(result.events, deployEvent("connect", percent-25, true))
		check := -1
		for index := previousConnect; 0 <= index && index < waveAt; index++ {
			if result.events[index] == "dns-check\t--service=connect\t--expected-version=2026.9.3+1036806790" {
				check = index
			}
		}
		if check < 0 {
			t.Errorf("the %d%% wave deploys at %d with no stop rule read since connect's last wave", percent, waveAt)
		}
	}
	// a hold before the 50% wave stops it whole
	stopped := runRollout(t, append(slices.Clone(held), "DNS_CHECK_AT=1")...)
	if stopped.exitCode != 65 || !strings.Contains(stopped.output, "the 50% wave stops: connect") || !slices.Contains(stopped.events, deployEvent("connect", 25, true)) {
		t.Fatalf("a hold before the 50%% wave: exit = %d; output=%s", stopped.exitCode, stopped.output)
	}
	for _, event := range stopped.events {
		if strings.Contains(event, "--percent=50") {
			t.Errorf("the held wave deployed: %s", event)
		}
	}
	// connect's canary unreadable stops the first wave, nothing deployed
	unread := runRollout(t, append(slices.Clone(held), "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(rolloutAllBurnGatedServices(), " "))...)
	if unread.exitCode != 65 || !strings.Contains(unread.output, "connect waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("connect's canary unread: exit = %d; output=%s", unread.exitCode, unread.output)
	}
	for _, event := range unread.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tmmm") {
			t.Errorf("a wave deployed with connect's canary unread: %s", event)
		}
	}
	overridden := runRollout(t, append(slices.Clone(held), "DNS_ROLLOUT_CHECK=", "ROLLOUT_STOP_OVERRIDE=connect dnssigner-edge-b")...)
	if overridden.exitCode != 0 || !slices.Contains(overridden.events, deployEvent("connect", 100, true)) {
		t.Errorf("connect overridden: exit = %d; output=%s", overridden.exitCode, overridden.output)
	}
	plain := runRollout(t)
	for _, event := range plain.events {
		if strings.HasPrefix(event, "dns-check") || event == "check-burn\t--service=connect" {
			t.Errorf("a release not holding the zone read %s", event)
		}
	}
}

// The signers' list is read and trusted before anything deploys: a services.yml that cannot be listed stops the
// release with its code, a DNS_NS_SIGNERS name services.yml does not run, or one given twice, fails closed with 64,
// and a release holding the zone with signers and no DNS_NS_SIGNERS waits with 65, since an NS edge's signer would
// deploy unheld.
func TestRolloutRefusesASignerListItCannotTrust(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		environment []string
		code        int
	}{
		{environment: []string{"FAIL_CONFIG_SERVICES=43"}, code: 43},
		{environment: []string{"DNS_NS_SIGNERS=dnssigner-edge-z"}, code: 64},
		{environment: []string{"DNS_NS_SIGNERS=dnssigner-edge-a dnssigner-edge-a"}, code: 64},
		{environment: []string{"DNSEDGE_ROLLOUT=1"}, code: 65},
		// nobody says whether the release holds the zone
		{environment: []string{"DNSEDGE_ROLLOUT="}, code: 65},
		{environment: []string{"DNSEDGE_ROLLOUT=yes", "DNS_NS_SIGNERS=dnssigner-edge-a"}, code: 65},
	} {
		result := runRollout(t, c.environment...)
		if result.exitCode != c.code {
			t.Errorf("%q: exit = %d, want %d; output=%s", c.environment, result.exitCode, c.code, result.output)
		}
		for _, event := range result.events {
			if strings.HasPrefix(event, "warpctl\tdeploy") || strings.HasPrefix(event, "message") {
				t.Errorf("%q: the release went on: %s", c.environment, event)
			}
		}
	}
	// with no signer in services.yml the zone may be held with no DNS_NS_SIGNERS, and nobody has to say
	for _, zone := range []string{"DNSEDGE_ROLLOUT=1", "DNSEDGE_ROLLOUT="} {
		if result := runRollout(t, zone, "CONFIG_SERVICES=api connect"); result.exitCode != 0 {
			t.Errorf("no signers, %s: exit = %d; output=%s", zone, result.exitCode, result.output)
		}
	}
}

// D-OPS-9's stop: a burn read before a wave stops that wave, and only that, before any of it deploys, the
// waves before it standing.
func TestRolloutBurnStopsTheNextWaveAndOnlyThat(t *testing.T) {
	t.Parallel()
	// the burn read of the 50% wave's third gated service, evs
	result := runRollout(t, fmt.Sprintf("BURN_AT_CHECK=%d", len(rolloutBurnGatedServices)+len(rolloutFirstPassBurnGatedServices)+3))
	if result.exitCode != 65 {
		t.Fatalf("rollout exit = %d, want 65; output=%s", result.exitCode, result.output)
	}
	if !slices.Contains(result.events, deployEvent("mxedge-platform", 25, true)) {
		t.Errorf("the 25%% wave before the burn did not deploy: %q", result.events)
	}
	for _, event := range result.events {
		if strings.Contains(event, "--percent=50") || strings.Contains(event, "--percent=75") {
			t.Errorf("the stopped wave deployed: %s", event)
		}
	}
	if last := result.events[len(result.events)-1]; last != "check-burn\t--service=evs" {
		t.Errorf("the rollout went on past the burn: %s", last)
	}
	if !strings.Contains(result.output, "the 50% wave stops: evs") {
		t.Errorf("output = %q", result.output)
	}
}

// A burn nothing can read stops the first wave, nothing deployed; an operator's override by name passes
// the stop and is posted.
func TestRolloutUnknownBurnStopsAndAnOverridePassesLogged(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "SLO_BURN_CHECK=")
	if result.exitCode != 65 || !strings.Contains(result.output, "dns waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("unknown: exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tmmm") {
			t.Errorf("a wave deployed with its burn unread: %s", event)
		}
	}
	// an override names one service: the others still stop the wave
	result = runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE=dns")
	if result.exitCode != 65 || !strings.Contains(result.output, "gkm waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("one override: exit = %d; output=%s", result.exitCode, result.output)
	}
	result = runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(rolloutAllBurnGatedServices(), " "))
	if result.exitCode != 0 {
		t.Fatalf("override: exit = %d; output=%s", result.exitCode, result.output)
	}
	for _, service := range rolloutBurnGatedServices {
		overrides := 0
		for _, event := range result.events {
			if event == "message\tmain "+service+": the SLO burn stop is overridden by name" {
				overrides++
			}
		}
		if overrides != 4 || !slices.Contains(result.events, deployEvent(service, 100, true)) {
			t.Errorf("override: %d overrides posted for %s, events %q", overrides, service, result.events)
		}
	}
}

// Only the sidecar's services are gated: a release with none of them in its waves reads no burn.
func TestRolloutGatesOnlyTheSidecarServices(t *testing.T) {
	t.Parallel()
	result := runRollout(t, "SINGLE_SERVICE=api")
	for _, event := range result.events {
		if strings.HasPrefix(event, "check-burn") {
			t.Errorf("a single deploy read a burn: %s", event)
		}
	}
	gated := runRollout(t)
	checks := 0
	for _, event := range gated.events {
		if strings.HasPrefix(event, "check-burn") {
			checks++
			service := strings.TrimPrefix(event, "check-burn\t--service=")
			if !slices.Contains(rolloutAllBurnGatedServices(), service) {
				t.Errorf("a burn read for %s", event)
			}
		}
	}
	if want := 4*len(rolloutBurnGatedServices) + len(rolloutFirstPassBurnGatedServices) + len(rolloutSinglePassBurnGatedServices); checks != want {
		t.Errorf("%d burn reads, want %d, each gated service once a wave it is in", checks, want)
	}
}

// smtpedge deploys once, in the last wave's single pass, ahead of the signers, and never in a staged wave
// or with --only-older (D-OPS-11). Its burn is read before the last wave, with the staged services', so a
// burning or unreadable smtpedge stops that wave before any of it deploys, the earlier waves standing
// (D-OPS-9), and an override by name passes it.
func TestRolloutDeploysSmtpEdgeOnceBehindItsBurn(t *testing.T) {
	t.Parallel()
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	deploys := []int{}
	burnReads := []int{}
	firstLastWaveDeploy := -1
	signerAt := -1
	for index, event := range result.events {
		if event == deployEvent("smtpedge", 100, false) {
			deploys = append(deploys, index)
		} else if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tsmtpedge\t") {
			t.Errorf("smtpedge deployed outside its one pass: %s", event)
		}
		if event == "check-burn\t--service=smtpedge" {
			burnReads = append(burnReads, index)
		}
		if firstLastWaveDeploy < 0 && event == deployEvent("mmm", 100, true) {
			firstLastWaveDeploy = index
		}
		if signerAt < 0 && event == deployEvent(rolloutSinglePassServices[slices.Index(rolloutSinglePassServices, "smtpedge")+1], 100, false) {
			signerAt = index
		}
	}
	if len(deploys) != 1 || len(burnReads) != 1 {
		t.Fatalf("smtpedge deploys at %v, its burn is read at %v, want once each", deploys, burnReads)
	}
	if !(burnReads[0] < firstLastWaveDeploy && firstLastWaveDeploy < deploys[0] && deploys[0] < signerAt) {
		t.Errorf("burn read at %d, the last wave starts at %d, smtpedge deploys at %d, the first signer at %d", burnReads[0], firstLastWaveDeploy, deploys[0], signerAt)
	}

	// its burn is the last read of the last wave
	burning := runRollout(t, fmt.Sprintf("BURN_AT_CHECK=%d", 4*len(rolloutBurnGatedServices)+len(rolloutFirstPassBurnGatedServices)+1))
	if burning.exitCode != 65 || !strings.Contains(burning.output, "the 100% wave stops: smtpedge") {
		t.Fatalf("burning: exit = %d; output=%s", burning.exitCode, burning.output)
	}
	if !slices.Contains(burning.events, deployEvent("mxedge-platform", 75, true)) {
		t.Errorf("the 75%% wave before the burn did not deploy: %q", burning.events)
	}
	// searchsigner is whole in its one pass too, at the head of the first wave
	wave := max(0, slices.Index(burning.events, deployEvent("searchsigner", 100, false))+1)
	for _, event := range burning.events[wave:] {
		if strings.Contains(event, "--percent=100") && !strings.Contains(event, "\tconfig-updater\t") && !strings.Contains(event, "\tgrafana\t") {
			t.Errorf("the stopped wave deployed: %s", event)
		}
	}

	// an override of every service of the first three waves still leaves smtpedge's unread burn to stop the last wave
	unread := runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(slices.Concat(rolloutBurnGatedServices, rolloutFirstPassBurnGatedServices), " "))
	if unread.exitCode != 65 || !strings.Contains(unread.output, "smtpedge waits: no SLO_BURN_CHECK reads its SLO burn") {
		t.Fatalf("unread: exit = %d; output=%s", unread.exitCode, unread.output)
	}
	if slices.Contains(unread.events, deployEvent("smtpedge", 100, false)) || slices.Contains(unread.events, deployEvent("mmm", 100, true)) {
		t.Errorf("the last wave deployed with smtpedge's burn unread: %q", unread.events)
	}
	overridden := runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(rolloutAllBurnGatedServices(), " "))
	if overridden.exitCode != 0 || !slices.Contains(overridden.events, deployEvent("smtpedge", 100, false)) ||
		!slices.Contains(overridden.events, "message\tmain smtpedge: the SLO burn stop is overridden by name") {
		t.Errorf("overridden: exit = %d, events %q; output=%s", overridden.exitCode, overridden.events, overridden.output)
	}
}

// searchsigner deploys once, whole, at the head of the first wave, ahead of any compute block, behind its own burn: a
// burn that cannot be read stops that wave with nothing deployed. An env whose services.yml runs no signer deploys
// compute without one.
func TestRolloutDeploysTheSearchSignerBeforeCompute(t *testing.T) {
	result := runRollout(t)
	if result.exitCode != 0 {
		t.Fatalf("rollout exit = %d; output=%s", result.exitCode, result.output)
	}
	signer := []int{}
	for index, event := range result.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tsearchsigner\t") {
			signer = append(signer, index)
		}
	}
	first := slices.Index(result.events, deployEvent("mmm", 25, true))
	compute := slices.Index(result.events, deployEvent("compute", 25, true))
	if len(signer) != 1 || result.events[signer[0]] != deployEvent("searchsigner", 100, false) || !(signer[0] < first && first < compute) {
		t.Errorf("the signer deploys at %v, the first wave's first service at %d, compute at %d", signer, first, compute)
	}

	unread := runRollout(t, "SLO_BURN_CHECK=", "ROLLOUT_STOP_OVERRIDE="+strings.Join(rolloutBurnGatedServices, " "))
	if unread.exitCode != 65 || !strings.Contains(unread.output, "the 25% wave stops: searchsigner") {
		t.Fatalf("unread: exit = %d; output=%s", unread.exitCode, unread.output)
	}
	for _, event := range unread.events {
		if strings.HasPrefix(event, "warpctl\tdeploy\tmain\tsearchsigner") || strings.HasPrefix(event, "warpctl\tdeploy\tmain\tmmm") {
			t.Errorf("the stopped wave deployed: %s", event)
		}
	}

	without := runRollout(t, "CONFIG_SERVICES=api connect dnssigner-edge-a")
	if without.exitCode != 0 || !slices.Contains(without.events, deployEvent("compute", 100, true)) {
		t.Fatalf("no signer: exit = %d; output=%s", without.exitCode, without.output)
	}
	for _, event := range without.events {
		if strings.Contains(event, "deploy\tmain\tsearchsigner") || event == "check-burn\t--service=searchsigner" {
			t.Errorf("no signer in services.yml: %s", event)
		}
	}
}

// run.sh builds smtpedge's image from server/cli/smtpedge before the rollout starts, so the single pass never
// promotes a tag nothing published.
func TestRunBuildsTheSmtpEdgeImageBeforeRollout(t *testing.T) {
	runData, err := os.ReadFile(filepath.Join(rolloutRoot(t), "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runSource := string(runData)
	rolloutAt := strings.Index(runSource, `source "$BUILD_HOME/all/deploy-rollout.zsh"`)
	buildAt := strings.Index(runSource, "(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/smtpedge/Makefile)\nerror_trap 'warpctl build smtpedge'")
	if rolloutAt < 0 || buildAt < 0 || rolloutAt < buildAt {
		t.Fatalf("run.sh does not build the smtpedge image before the rollout: build at %d, rollout at %d", buildAt, rolloutAt)
	}
	if !slices.Contains(rolloutImageServices(t), "smtpedge") {
		t.Error("the images run.sh publishes leave out smtpedge")
	}
}
