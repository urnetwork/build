# Sourced by the release entrypoint (run.sh), never run on its own.
#
# The GeoLite2 and ARIN databases: the release's ip-databases stage, and the
# scheduled IP-database-only run (BUILD_IP_DATABASES_ONLY=1, the builder's
# daily network.ur.ipdb job in xops builder/BUILD.md). ARINDB review
# 2026-11-28: the refresh ran only inside full releases, after every app
# build, so it stopped whenever a release stopped earlier (9 of the 24
# releases from 11-13 to 11-27) or none ran (11-22 to 11-27), and the served
# database aged past five days.

# The supply gate (2026-12-09). Risk removes a provider from every bucket and
# always follows the latest ARIN database, so the canary cannot fall back from
# a build that marks providers' addresses risky: only a corrected release
# repairs it, after the supply is gone. On 2026-11-29 a build that pinned the
# Spamhaus DROP lists hid about 55% of the online pool for over ten hours. The
# gate measures every new build against the database in force, before
# anything is published, with the selected Server's arindbctl supply-change:
# the share of the risky address space in force that the new build adds, and
# of the quality-verified space it takes away, in IPv4 and in IPv6. Raw
# provider addresses are never stored, so the measure is address space, not
# providers. When the largest of the four shares is above the limit
# (max_change below), nothing is published, the release message says what
# changed and the build fails.
#
# The limit is 5%, set from history: supply-change over the 41 consecutive
# published builds from 2026-10-18 to 2026-12-09 found
# - at most 0.2% for an ordinary build;
# - 1.34% (risk, IPv4) for the first build after an 18-day gap in refreshes
#   (2026-11-14), and 0.79% and 0.68% (risk, IPv4 and IPv6) for the 2026-12-03
#   build that pinned the relay egress geofeeds again;
# - 19.68% (IPv4) and 28.95% (IPv6) for the 2026-11-29 build, which removed
#   about 55% of the online pool.
# 5% is about 3.7 times the largest ordinary change and about a quarter of the
# 2026-11-29 IPv4 change. Address space and providers do not move together:
# the 2026-11-22 build's 0.21% took about 1-4% of the online pool out in the
# canary (urnetwork_stats_arindb_loss_ratio), so the canary's
# ArinDbRiskSupplyLoss stays the measure of providers, after deployment.
#
# ARIN_SUPPLY_GATE_ACCEPT=<build epoch>:<percent>, set for one rerun, ships a
# held build anyway: it applies only while the database in force is the one
# built at <build epoch> (the held message names it), and only to a change of
# at most <percent>. Once the accepted build is published it is the database
# in force, so the value can accept nothing later. Each acceptance is
# announced and recorded in the release message.
arin_supply_gate () {
    local arindbctl="$1" database="$2" config_root="$3" report="$4"
    # the limit, from the history above; not a setting
    local max_change=0.05
    local limit_percent
    limit_percent="$(jq -nr --argjson limit "$max_change" '$limit * 100')%" || return $?
    ARIN_SUPPLY_GATE_NOTE=''
    if ! "$arindbctl" supply-change \
            --database "$database" \
            --previous-config "$config_root" \
            --previous-env "$BUILD_ENV" > "$report"; then
        builder_message "error: ARIN supply gate: arindbctl supply-change could not measure \`${EXTERNAL_WARP_VERSION}\` against the database in force (errors above), so nothing is published. The held build is $database."
        return 1
    fi
    local change='' percent='' largest='' summary='' previous_epoch='' previous_path=''
    if ! change=$(jq -er '.change | numbers' "$report") ||
            ! percent=$(jq -er '.change * 10000 | round / 100' "$report") ||
            ! largest=$(jq -er '.largest | strings' "$report") ||
            ! summary=$(jq -er '.summary | strings' "$report") ||
            ! previous_epoch=$(jq -r '.previous.build_epoch // empty' "$report") ||
            ! previous_path=$(jq -r '.previous.path // empty' "$report"); then
        builder_message "error: ARIN supply gate: unreadable supply-change report $report for \`${EXTERNAL_WARP_VERSION}\`, so nothing is published. The held build is $database."
        return 1
    fi
    if jq -e --argjson limit "$max_change" '.change <= $limit' "$report" > /dev/null; then
        ARIN_SUPPLY_GATE_NOTE="; supply gate: largest change ${percent}% (${largest}), limit ${limit_percent}"
        return 0
    fi
    local accept="${ARIN_SUPPLY_GATE_ACCEPT:-}"
    if [[ -n "$accept" && "$accept" =~ '^([0-9]+):([0-9]+([.][0-9]+)?)$' ]] &&
            [[ -n "$previous_epoch" && "${match[1]}" = "$previous_epoch" ]] &&
            jq -e --argjson accepted "${match[2]}" '.change * 100 <= $accepted' "$report" > /dev/null; then
        ARIN_SUPPLY_GATE_NOTE="; supply gate: largest change ${percent}% (${largest}), above the ${limit_percent} limit, accepted by ARIN_SUPPLY_GATE_ACCEPT=${accept}"
        builder_message "warning: ARIN supply gate: ARIN_SUPPLY_GATE_ACCEPT=${accept} ships \`${EXTERNAL_WARP_VERSION}\` although its largest change against the database in force (built at ${previous_epoch}, ${previous_path}) is ${percent}% (${largest}), above the ${limit_percent} limit: ${summary}"
        return 0
    fi
    local accept_note=''
    if [[ -n "$accept" ]]; then
        accept_note=" ARIN_SUPPLY_GATE_ACCEPT=${accept} does not accept it: it must name the database in force, built at ${previous_epoch}, and a change of at least ${percent}%."
    fi
    local suggested
    suggested=$(jq -r '.change * 100 | ceil + 1' "$report") || suggested=''
    builder_message "error: ARIN supply gate held \`${EXTERNAL_WARP_VERSION}\`: its largest change against the database in force is ${percent}% (${largest}), above the ${limit_percent} limit, so nothing is published and the build stops. ${summary}. Inspect the newly risky sources named here, the held build $database and its report $report against the database in force $previous_path (built at ${previous_epoch}), and the feeds and rules changed since (server arindbctl, config ${BUILD_ENV}/arindb.yml).${accept_note} To ship it anyway, rerun once with ARIN_SUPPLY_GATE_ACCEPT=${previous_epoch}:${suggested}."
    return 1
}

# Generate both databases from the selected versioned Server before packaging
# config. Ordinary local builds may keep using their existing cache; this is
# the explicit all-release refresh workflow, not a service startup gate.
# arindbctl update refreshes GeoLite2 and ARIN, builds the registration
# database, pins fresh evidence for the required reviewed subscriber catalog,
# runs the subscriber augmentation, audits the catalog and validates the result
# against RIPE Atlas. Only GeoLite2, ARIN and the RIS routing snapshots are
# required; other evidence that is unavailable upstream is left out and named
# in arindb/update-manifest.json and the release message.
refresh_ip_databases () {
    local geoip_config="${GEOIP_CONF_FILE:-$WARP_HOME/vault/mm-geoip.yml}"
    local arin_credentials="${ARIN_CREDENTIALS_FILE:-$WARP_HOME/vault/arin.yml}"
    local arin_rules="${ARIN_RULES_FILE:-$WARP_HOME/config/$BUILD_ENV/arindb.yml}"
    local subscriber_catalog="${ARIN_SUBSCRIBER_CATALOG_FILE:-$WARP_HOME/config/$BUILD_ENV/arindb-subscribers/catalog.yml}"
    if [ ! -f "$geoip_config" ] || [ ! -r "$geoip_config" ]; then
        print -u2 -- "IP refresh requires readable GEOIP_CONF_FILE: $geoip_config"
        return 1
    fi
    if [ ! -f "$arin_credentials" ] || [ ! -r "$arin_credentials" ]; then
        print -u2 -- "IP refresh requires readable ARIN_CREDENTIALS_FILE: $arin_credentials"
        return 1
    fi
    if [ ! -f "$arin_rules" ] || [ ! -r "$arin_rules" ]; then
        print -u2 -- "IP refresh requires readable ARIN_RULES_FILE with reviewed classifier rules: $arin_rules"
        return 1
    fi
    local -a update_args
    update_args=()
    if [ ! -f "$subscriber_catalog" ] || [ ! -r "$subscriber_catalog" ]; then
        # Every full release retains the reviewed subscriber identities.
        # A missing default or override must not drop their augmentation.
        print -u2 -- "IP refresh requires readable ARIN_SUBSCRIBER_CATALOG_FILE: $subscriber_catalog"
        return 1
    fi
    update_args+=(--subscriber-catalog "$subscriber_catalog")
    # The relay egress geofeeds and the Spamhaus DROP lists are pinned by
    # every arindbctl update (server 2026-11-28); there is no flag to pass.
    local config_root="$WARP_HOME/config"
    local geoip_target="$config_root/all/mmdb/$WARP_VERSION"
    local arin_target="$config_root/all/arindb/$WARP_VERSION"
    if [ -e "$geoip_target" ] || [ -L "$geoip_target" ] || [ -e "$arin_target" ] || [ -L "$arin_target" ]; then
        print -u2 -- "IP refresh version already exists; existing cache versions are never replaced"
        return 1
    fi
    local ipdb_out="${BUILD_OUT:-$BUILD_HOME/out}/ip-databases"
    mkdir -p -- "$ipdb_out" || return $?
    ipdb_out=$(cd "$ipdb_out" && pwd -P) || return $?
    local ipdb_work
    ipdb_work=$(mktemp -d "$ipdb_out/refresh.XXXXXXXX") || return $?
    (cd "$BUILD_HOME/server${GO_MOD_SUFFIX}" &&
        go build -ldflags "-X main.Version=$WARP_VERSION" -o "$ipdb_work/arindbctl" ./arindbctl) || return $?
    # The canary copies the previously selected database beside the new build
    # as arin-old.mmdb: exactly the file a $BUILD_ENV process opens before
    # this release is added, or the operator's pin. With the published canary
    # decision, the copy follows the database the decision protects, so a
    # rejected latest never becomes the next release's baseline, and a
    # decision it cannot follow pauses the ARIN refresh while GeoLite2 still
    # refreshes. A copy arindbctl refuses never fails the release; the update
    # summary says the release ships without a canary.
    local copy_note='' arin_pause=''
    # A paused ARIN refresh deliberately publishes no new ARIN directory.
    # Retain the actual publication in one fixed checkpoint directory so
    # resume verifies either outcome without requiring a nonexistent file.
    local ipdb_checkpoint="$ipdb_out/release-$WARP_VERSION"
    if [ -n "${ARIN_PREVIOUS_DATABASE_FILE:-}" ]; then
        update_args+=(--previous-database "$ARIN_PREVIOUS_DATABASE_FILE")
    elif [ -n "${ARIN_CANARY_DECISION_FILE:-}" ]; then
        local baseline=''
        if ! baseline=$("$ipdb_work/arindbctl" canary-baseline \
                --decision "$ARIN_CANARY_DECISION_FILE" \
                --previous-config "$config_root" \
                --previous-env "$BUILD_ENV"); then
            baseline="pause arindbctl canary-baseline failed"
        fi
        case "$baseline" in
            copy)
                update_args+=(--previous-config "$config_root" --previous-env "$BUILD_ENV")
                ;;
            "pin "?*)
                update_args+=(--previous-database "${baseline#pin }")
                copy_note=" (canary baseline pinned to the protected ${baseline#pin })"
                ;;
            "pause "?*)
                arin_pause="${baseline#pause }"
                ;;
            *)
                arin_pause='unrecognized canary-baseline response'
                ;;
        esac
    else
        update_args+=(--previous-config "$config_root" --previous-env "$BUILD_ENV")
        copy_note=' (canary copy-forward not gated: ARIN_CANARY_DECISION_FILE is unset)'
    fi
    if [ -n "$arin_pause" ]; then
        # The canary decision cannot be followed, so no ARIN database is
        # published and the previous ARIN release stays selected. GeoLite2
        # refreshes on its own.
        "$ipdb_work/arindbctl" geolite2 refresh \
            --geoip-config "$geoip_config" \
            --output "$ipdb_work/geolite2" \
            --timeout 2h || return $?
        if [ -e "$geoip_target" ] || [ -L "$geoip_target" ]; then
            print -u2 -- "GeoLite2 refresh version appeared during generation; nothing published"
            return 1
        fi
        mkdir -p -- "$config_root/all/mmdb" || return $?
        mv -- "$ipdb_work/geolite2" "$geoip_target" || return $?
        (cd "$config_root" &&
            git add -- "all/mmdb/$WARP_VERSION" &&
            if ! git diff --cached --quiet -- "all/mmdb/$WARP_VERSION"; then
                git commit -m "${EXTERNAL_WARP_VERSION} GeoLite2 database" -- "all/mmdb/$WARP_VERSION" &&
                git_push_generated_paths "all/mmdb/$WARP_VERSION"
            fi) || return $?
        mkdir -- "$ipdb_checkpoint" || return $?
        cp -R -- "$geoip_target" "$ipdb_checkpoint/mmdb" || return $?
        print -r -- "ARIN paused: $arin_pause" > "$ipdb_checkpoint/summary.txt" || return $?
        builder_message "GeoLite2 database refreshed for \`${EXTERNAL_WARP_VERSION}\`. ARIN refresh paused, so the previous ARIN release stays selected: ${arin_pause}"
        return 0
    fi
    # Nothing is published unless every required database validates. The
    # subscriber evidence, registration base, audit and validation stay in
    # $ipdb_work/bundle/subscriber-evidence for review; they are not config.
    "$ipdb_work/arindbctl" update \
        --geoip-config "$geoip_config" \
        --credentials "$arin_credentials" \
        --rules "$arin_rules" \
        "${update_args[@]}" \
        --output "$ipdb_work/bundle" \
        --timeout 2h || return $?
    # The supply gate (arin_supply_gate): a build that changes too much of the
    # address space the database in force classifies is never published.
    arin_supply_gate "$ipdb_work/arindbctl" "$ipdb_work/bundle/arindb/arin.mmdb" \
        "$config_root" "$ipdb_work/supply-change.json" || return $?
    if [ -e "$geoip_target" ] || [ -L "$geoip_target" ] || [ -e "$arin_target" ] || [ -L "$arin_target" ]; then
        print -u2 -- "IP refresh version appeared during generation; nothing published"
        return 1
    fi
    mkdir -p -- "$config_root/all/mmdb" "$config_root/all/arindb" || return $?
    mv -- "$ipdb_work/bundle/mmdb" "$geoip_target" || return $?
    if ! mv -- "$ipdb_work/bundle/arindb" "$arin_target"; then
        # Restore the still-private first half if the second rename failed.
        mv -- "$geoip_target" "$ipdb_work/bundle/mmdb" || return $?
        return 1
    fi
    # Processes read only the newest arindb release directory, and its
    # arin-old.mmdb already holds the canary's copy of the previous database
    # (server arindbctl/ARINDB.md, "Release directories"). The older
    # directories go in the same commit, so the config image and every host's
    # config tree carry one database pair instead of one per release.
    local old_arin_release
    for old_arin_release in "$config_root/all/arindb"/*(N/); do
        [[ "${old_arin_release:t}" = "$WARP_VERSION" ]] && continue
        rm -rf -- "$old_arin_release" || return $?
    done
    (cd "$config_root" &&
        git add -A -- "all/mmdb/$WARP_VERSION" "all/arindb" &&
        if ! git diff --cached --quiet -- "all/mmdb/$WARP_VERSION" "all/arindb"; then
            git commit -m "${EXTERNAL_WARP_VERSION} GeoLite2 and ARIN databases" -- \
                "all/mmdb/$WARP_VERSION" "all/arindb" &&
            git_push_generated_paths "all/mmdb/$WARP_VERSION" "all/arindb"
        fi) || return $?
    local update_summary=''
    if [ -r "$ipdb_work/bundle/update-summary.txt" ]; then
        update_summary=$(<"$ipdb_work/bundle/update-summary.txt")
    fi
    mkdir -- "$ipdb_checkpoint" || return $?
    cp -R -- "$geoip_target" "$ipdb_checkpoint/mmdb" || return $?
    cp -R -- "$arin_target" "$ipdb_checkpoint/arindb" || return $?
    print -r -- "${update_summary:-no update summary}${copy_note}${ARIN_SUPPLY_GATE_NOTE}" > "$ipdb_checkpoint/summary.txt" || return $?
    builder_message "GeoLite2 and ARIN databases refreshed for \`${EXTERNAL_WARP_VERSION}\`: ${update_summary:-no update summary}${copy_note}${ARIN_SUPPLY_GATE_NOTE}"
}

# A scheduled IP-database-only run. It refreshes and publishes both databases
# exactly as a release's ip-databases stage does, from the main checkouts the
# release pulls have just updated, under a version of its own, then stops: no
# version is staged, no draft release or checkpoint journal is written, and
# delivery to the hosts (a config-updater release) and the restarts that open
# the new pair stay with the gated deploys.
ip_databases_only () {
    local base seconds
    base=$(warpctl ls version) || return $?
    if [[ ! "$base" =~ '^[0-9]+\.[0-9]+\.[0-9]+$' ]]; then
        print -u2 -- "IP-database-only run: unexpected release version '$base'"
        return 1
    fi
    seconds=$(date -u +%s) || return $?
    # warpctl's version code is seconds since 2023-05-23 times ten, its last
    # digit left for flavors (releases use 0, 2 and 3). 1 marks this run, so
    # its version never names a release's and sorts by time among them.
    export WARP_VERSION_CODE=$(( (seconds - 1684800000) * 10 + 1 ))
    export WARP_VERSION="$base+$WARP_VERSION_CODE"
    export EXTERNAL_WARP_VERSION="$base-$WARP_VERSION_CODE"
    # the unversioned main checkout; a release rewrites module paths later
    GO_MOD_SUFFIX=''
    # Outputs stay out of the release's synced BUILD_OUT; the newest four
    # entries (two runs: a work directory and a checkpoint copy each) remain.
    export BUILD_OUT="$BUILD_HOME/out-ip-databases"
    mkdir -p -- "$BUILD_OUT/ip-databases" || return $?
    local -a entries
    entries=("$BUILD_OUT/ip-databases"/*(N/om))
    local entry
    for entry in "${(@)entries[5,-1]}"; do
        rm -rf -- "$entry" || return $?
    done
    builder_message "IP-database-only run \`$EXTERNAL_WARP_VERSION\`: refreshing GeoLite2 and ARIN"
    refresh_ip_databases
}
