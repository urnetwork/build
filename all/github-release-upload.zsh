#!/usr/bin/env zsh

# Upload one asset to an already-created GitHub release. HTTP failures are
# inspected without printing request headers, so the bearer token can never
# enter the build log.
#
# Every request has a connect timeout and a stall abort, but the upload has no
# cap on its total time: a large asset over the site's uplink can be slow and
# still be moving, while one that moves under GITHUB_UPLOAD_STALL_BYTES_PER_SECOND
# for GITHUB_UPLOAD_STALL_SECONDS is dead (on 2026-12-11 a tarball upload with
# no timeout at all hung the nightly for hours).
#
# Explicit primary/secondary rate-limit responses are definite rejections and
# are retried as GitHub documents them. The upload server doesn't say when the
# key's hour ends, so the script then asks the API. A transport failure or a 5xx is
# ambiguous after the body was sent: GitHub may hold the whole asset, or an
# incomplete one in state "starter" that makes a second POST fail with 422
# already_exists. So before trying again, the script lists the release's
# assets. An asset of this name that is uploaded with this file's size and
# sha256 means the upload landed; a "starter" one is the failed attempt's
# leftover and is deleted; anything else is left alone and the upload fails.
# Every retry waits a backoff and stays inside the attempt and wait budgets.

setopt localoptions nounset

if (( $# != 3 )); then
    print -u2 -- "usage: $0 <release-upload-url> <asset-name> <asset-path>"
    exit 64
fi

upload_url="$1"
asset_name="$2"
asset_path="$3"
max_attempts="${GITHUB_UPLOAD_MAX_ATTEMPTS:-4}"
max_wait_seconds="${GITHUB_UPLOAD_MAX_WAIT_SECONDS:-3700}"
fallback_delay_seconds="${GITHUB_UPLOAD_RETRY_DELAY_SECONDS:-60}"
connect_timeout_seconds="${GITHUB_UPLOAD_CONNECT_TIMEOUT_SECONDS:-30}"
stall_seconds="${GITHUB_UPLOAD_STALL_SECONDS:-120}"
stall_bytes_per_second="${GITHUB_UPLOAD_STALL_BYTES_PER_SECOND:-1024}"

for setting in "$max_attempts" "$max_wait_seconds" "$fallback_delay_seconds" \
    "$connect_timeout_seconds" "$stall_seconds" "$stall_bytes_per_second"; do
    if [[ "$setting" != <-> ]]; then
        print -u2 -- "github release upload $asset_name: retry and timeout settings must be non-negative integers"
        exit 64
    fi
done
if (( max_attempts < 1 )); then
    print -u2 -- "github release upload $asset_name: GITHUB_UPLOAD_MAX_ATTEMPTS must be at least 1"
    exit 64
fi
# zero would turn the timeout or the stall check off
if (( connect_timeout_seconds < 1 || stall_seconds < 1 || stall_bytes_per_second < 1 )); then
    print -u2 -- "github release upload $asset_name: the connect timeout and the stall settings must be at least 1"
    exit 64
fi
if [[ ! -f "$asset_path" ]]; then
    print -u2 -- "github release upload $asset_name: asset is not a regular file"
    exit 66
fi

# The release's REST address, to list and delete its assets after an
# ambiguous failure. GitHub takes uploads at uploads.github.com and everything
# else at api.github.com; any other origin (a test's server) serves both.
# Without a release address there is no way to look, so an ambiguous failure
# is not retried.
assets_api=""
asset_api=""
limits_api=""
if [[ "$upload_url" =~ '^(https?://[^/?#]+)(/repos/[^/?#]+/[^/?#]+/releases/)([0-9]+)/assets$' ]]; then
    api_origin="${match[1]}"
    if [[ "$api_origin" == https://uploads.github.com ]]; then
        api_origin=https://api.github.com
    fi
    assets_api="$api_origin${match[2]}${match[3]}/assets"
    asset_api="$api_origin${match[2]}assets"
    limits_api="$api_origin/rate_limit"
fi

# curl's exit codes for a connection or transfer that failed on the network:
# 5 and 6 resolve, 7 connect, 16 HTTP/2, 18 partial transfer, 28 timeout or
# stall, 35 TLS handshake, 52 empty reply, 55 send, 56 receive, 92 HTTP/2 stream
retryable_transport_codes=(5 6 7 16 18 28 35 52 55 56 92)

upload_temp=$(mktemp -d "${TMPDIR:-/tmp}/urnetwork-github-upload.XXXXXX") || exit $?
response_body="$upload_temp/body"
response_headers="$upload_temp/headers"
cleanup_upload_temp () {
    rm -f -- "$response_body" "$response_headers"
    rmdir -- "$upload_temp" 2>/dev/null
}
trap cleanup_upload_temp EXIT

github_upload_header () {
    awk -v wanted="$1" '
        BEGIN { wanted = tolower(wanted) ":" }
        {
            sub(/\r$/, "")
            if (index(tolower($0), wanted) == 1) {
                value = $0
                sub(/^[^:]*:[[:space:]]*/, "", value)
            }
        }
        END { if (value != "") print value }
    ' "$response_headers"
}

github_upload_message () {
    local message
    message=$(jq -r 'if type == "object" and (.message | type == "string") then .message else empty end' "$response_body" 2>/dev/null)
    if [[ -z "$message" ]]; then
        message="response did not include a JSON message"
    fi
    message="${message//$'\r'/ }"
    message="${message//$'\n'/ }"
    if (( ${#message} > 300 )); then
        message="${message[1,300]}..."
    fi
    print -r -- "$message"
}

transport_detail () {
    local detail="curl transport error $1"
    if (( $1 == 28 )); then
        detail+=" (no connection within ${connect_timeout_seconds}s, or under ${stall_bytes_per_second} bytes/s for ${stall_seconds}s)"
    fi
    print -r -- "$detail"
}

# github_api METHOD URL: one small REST request (a listing or a delete), with
# the same connect timeout and stall abort plus a cap on its total time. The
# HTTP status goes to api_status and the body to $response_body.
github_api () {
    : > "$response_body"
    : > "$response_headers"
    api_status=$(curl -s -S \
        --connect-timeout "$connect_timeout_seconds" \
        --speed-limit "$stall_bytes_per_second" \
        --speed-time "$stall_seconds" \
        --max-time $(( connect_timeout_seconds + stall_seconds )) \
        --output "$response_body" \
        --dump-header "$response_headers" \
        --write-out '%{http_code}' \
        -X "$1" \
        -H 'Accept: application/vnd.github+json' \
        -H 'X-GitHub-Api-Version: 2022-11-28' \
        -H "Authorization: Bearer ${GITHUB_API_KEY:-}" \
        "$2")
}

# github_hourly_limit: GitHub's upload server refuses a key that has used up
# its hourly allowance without the headers that say when the hour ends. This
# asks the API, in a request GitHub doesn't count, and sets rate_limit,
# rate_remaining, rate_reset and rate_resource. Returns 1, and leaves them
# alone, when the hour isn't used up or GitHub doesn't say.
github_hourly_limit () {
    local limit
    [[ -n "$limits_api" ]] || return 1
    github_api GET "$limits_api" && [[ "$api_status" == 200 ]] || return 1
    limit=$(jq -r '.resources.core | select(.remaining == 0) | "\(.limit) \(.reset)"' "$response_body" 2>/dev/null)
    [[ "$limit" =~ '^([0-9]{1,12}) ([0-9]{1,12})$' ]] || return 1
    rate_limit="${match[1]}"
    rate_remaining=0
    rate_reset="${match[2]}"
    rate_resource=core
}

# github_api_refusal WHAT: after a non-2xx answer, says whether to try later
# (20: a rate limit or a server error) or to stop (22).
github_api_refusal () {
    reconcile_detail="$1 returned HTTP $api_status: $(github_upload_message)"
    if [[ "$api_status" == (403|429|5<->) ]]; then
        return 20
    fi
    return 22
}

# github_upload_reconcile: after an ambiguous failure, looks at what the
# release holds under this asset's name. Returns 0 when nothing is there (or
# the failed attempt's "starter" leftover was just deleted), so the upload is
# sent again; 10 when the upload landed, its asset in landed_asset; 20 when
# the listing or the delete failed in a way that may pass later; and 22 when
# an asset is there that this script must not touch.
github_upload_reconcile () {
    local listing page_count rc asset_id asset_state remote_size remote_digest local_size local_digest
    local -a lines found
    integer page
    reconcile_detail=""
    for (( page = 1; page <= 100; page++ )); do
        github_api GET "$assets_api?per_page=100&page=$page"
        rc=$?
        if (( rc != 0 )); then
            reconcile_detail="listing the release's assets failed: $(transport_detail $rc)"
            return 20
        fi
        if [[ "$api_status" != 2<-> ]]; then
            github_api_refusal "listing the release's assets"
            return $?
        fi
        listing=$(jq -r -c --arg name "$asset_name" '
            if type != "array" then error("not a list") else
                (length | tostring), (.[] | select(.name == $name))
            end' "$response_body" 2>/dev/null)
        if (( $? != 0 )) || [[ -z "$listing" ]]; then
            reconcile_detail="listing the release's assets returned something that is not a list of assets"
            return 20
        fi
        lines=("${(@f)listing}")
        page_count="${lines[1]}"
        found+=("${(@)lines[2,-1]}")
        if [[ "$page_count" != <-> ]] || (( page_count < 100 )); then
            break
        fi
    done
    if (( page > 100 )); then
        reconcile_detail="the release's asset listing exceeded its bound of 100 pages"
        return 22
    fi
    if (( ${#found} == 0 )); then
        return 0
    fi
    if (( ${#found} > 1 )); then
        reconcile_detail="the release has ${#found} assets named $asset_name; leaving them alone"
        return 22
    fi
    asset_id=$(jq -r '.id // empty | tostring' <<< "${found[1]}")
    asset_state=$(jq -r '.state // empty | tostring' <<< "${found[1]}")
    remote_size=$(jq -r '.size // empty | tostring' <<< "${found[1]}")
    remote_digest=$(jq -r '.digest // empty | tostring' <<< "${found[1]}")
    if [[ "$asset_state" == starter ]]; then
        if [[ "$asset_id" != <-> ]]; then
            reconcile_detail="the release has an incomplete asset named $asset_name without a usable id; leaving it alone"
            return 22
        fi
        github_api DELETE "$asset_api/$asset_id"
        rc=$?
        if (( rc != 0 )); then
            reconcile_detail="deleting the incomplete asset $asset_id failed: $(transport_detail $rc)"
            return 20
        fi
        # 404: it is gone already
        if [[ "$api_status" != (204|404) ]]; then
            github_api_refusal "deleting the incomplete asset $asset_id"
            return $?
        fi
        print -u2 -- "github release upload $asset_name: deleted asset $asset_id, the incomplete (\"starter\") upload the failed attempt left on the release"
        return 0
    fi
    if [[ "$asset_state" == uploaded ]]; then
        local_size=$(wc -c < "$asset_path" | tr -d ' ')
        local_digest="sha256:$(shasum -a 256 "$asset_path" | awk '{print $1}')"
        if [[ "$remote_size" == "$local_size" && "$remote_digest" == "$local_digest" ]]; then
            landed_asset="${found[1]}"
            return 10
        fi
        reconcile_detail="the release has an uploaded asset named $asset_name whose size or sha256 differs from this file (size ${remote_size:-unknown}, digest ${remote_digest:-none}); leaving it alone"
        return 22
    fi
    reconcile_detail="the release has an asset named $asset_name in state '${asset_state:-unknown}'; leaving it alone"
    return 22
}

integer attempt=1
integer total_wait=0
integer reconcile_needed=0
integer last_exit=22
integer delay_seconds
landed_asset=""
while (( attempt <= max_attempts )); do
    retry_detail=""
    # -1: the backoff below decides
    delay_seconds=-1

    if (( reconcile_needed )); then
        github_upload_reconcile
        case $? in
            0)
                reconcile_needed=0
                ;;
            10)
                print -u2 -- "github release upload $asset_name: the failed attempt's upload landed (same size and sha256 on the release); not sending it again"
                print -r -- "$landed_asset"
                exit 0
                ;;
            20)
                retry_detail="$reconcile_detail"
                ;;
            *)
                print -u2 -- "github release upload $asset_name: after a failed attempt, $reconcile_detail"
                exit 22
                ;;
        esac
    fi

    if (( ! reconcile_needed )); then
        : > "$response_body"
        : > "$response_headers"
        http_status=$(curl -s -S -L \
            --connect-timeout "$connect_timeout_seconds" \
            --speed-limit "$stall_bytes_per_second" \
            --speed-time "$stall_seconds" \
            --output "$response_body" \
            --dump-header "$response_headers" \
            --write-out '%{http_code}' \
            -X POST \
            -H 'Accept: application/vnd.github+json' \
            -H 'X-GitHub-Api-Version: 2022-11-28' \
            -H 'Content-Type: application/octet-stream' \
            -H "Authorization: Bearer ${GITHUB_API_KEY:-}" \
            "$upload_url?name=$asset_name" \
            --data-binary "@$asset_path")
        curl_status=$?
        if (( curl_status != 0 )); then
            if [[ -z "$assets_api" ]] || (( ! ${retryable_transport_codes[(Ie)$curl_status]} )); then
                print -u2 -- "github release upload $asset_name: $(transport_detail $curl_status); not retrying an upload it cannot check"
                exit $curl_status
            fi
            last_exit=$curl_status
            reconcile_needed=1
            retry_detail="$(transport_detail $curl_status)"
        else
            if [[ "$http_status" != <-> ]] || (( ${#http_status} != 3 )); then
                print -u2 -- "github release upload $asset_name: curl returned invalid HTTP status '$http_status'"
                exit 22
            fi

            integer http_code=$http_status
            if (( http_code >= 200 && http_code < 300 )); then
                cat "$response_body"
                exit 0
            fi

            message=$(github_upload_message)
            retry_after=$(github_upload_header retry-after)
            rate_limit=$(github_upload_header x-ratelimit-limit)
            rate_remaining=$(github_upload_header x-ratelimit-remaining)
            rate_reset=$(github_upload_header x-ratelimit-reset)
            rate_resource=$(github_upload_header x-ratelimit-resource)
            request_id=$(github_upload_header x-github-request-id)
            message_lower="${message:l}"
            rate_limited=0
            if (( http_code == 429 )); then
                rate_limited=1
            elif (( http_code == 403 )) && \
                { [[ "$rate_remaining" == 0 ]] || [[ "$retry_after" == <-> ]] || \
                  [[ "$message_lower" == *"rate limit"* ]] || [[ "$message_lower" == *"temporarily blocked"* ]]; }; then
                rate_limited=1
            fi

            wait_source="no header sets the wait"
            if [[ "$retry_after" == <-> ]]; then
                wait_source="wait set by retry-after"
            elif [[ "$rate_remaining" == 0 && "$rate_reset" == <-> ]]; then
                wait_source="hourly limit, wait set by x-ratelimit-reset"
            elif (( rate_limited )) && github_hourly_limit; then
                wait_source="hourly limit, wait set by the API's rate_limit answer"
            fi
            if [[ "$rate_limit" == <-> ]] && (( rate_limit < 5000 )); then
                wait_source+="; GitHub allows this key only $rate_limit requests an hour (usual: 5000)"
            fi

            detail="HTTP $http_code: $message; request-id=${request_id:-unknown}; rate-resource=${rate_resource:-unknown}; rate-remaining=${rate_remaining:-unknown}; rate-reset=${rate_reset:-unknown}; retry-after=${retry_after:-unknown}"
            last_exit=22
            if (( rate_limited )); then
                retry_detail="$detail; $wait_source"
                if [[ "$retry_after" == <-> ]]; then
                    delay_seconds=$retry_after
                elif [[ "$rate_remaining" == 0 && "$rate_reset" == <-> ]]; then
                    now_epoch=$(date +%s)
                    delay_seconds=$(( rate_reset - now_epoch + 1 ))
                    if (( delay_seconds < 1 )); then
                        delay_seconds=1
                    fi
                fi
            elif (( http_code >= 500 )) && [[ -n "$assets_api" ]]; then
                # a server error can come after GitHub kept some or all of it
                retry_detail="$detail"
                reconcile_needed=1
            else
                print -u2 -- "github release upload $asset_name: $detail; not retrying a non-rate-limit response"
                exit 22
            fi
        fi
    fi

    if (( attempt >= max_attempts )); then
        print -u2 -- "github release upload $asset_name: $retry_detail; retry limit reached ($attempt/$max_attempts)"
        exit $last_exit
    fi
    if (( delay_seconds < 0 )); then
        delay_seconds=$(( fallback_delay_seconds * (1 << (attempt - 1)) ))
    fi
    if (( total_wait + delay_seconds > max_wait_seconds )); then
        print -u2 -- "github release upload $asset_name: $retry_detail; required wait ${delay_seconds}s exceeds remaining retry budget $(( max_wait_seconds - total_wait ))s"
        exit $last_exit
    fi

    print -u2 -- "github release upload $asset_name: $retry_detail; retrying in ${delay_seconds}s ($attempt/$max_attempts)"
    sleep "$delay_seconds" || exit $?
    total_wait=$(( total_wait + delay_seconds ))
    attempt=$(( attempt + 1 ))
done

exit 22
