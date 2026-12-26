#!/usr/bin/env zsh

# The release hold (xops builder/BUILD.md, "Release hold"): while the file
# .release-hold is in WARP_HOME, no run migrates Main or promotes a service by
# itself. The builder's wrapper reads it before a run starts; here it is read
# again right before the Main migration and before every promotion, for a hold
# that comes while a release builds or rolls out. Whatever stands at the name
# holds, and its text says who holds the release and why.
#
# A release under a hold goes out by hand: finish-connect-rollout.zsh and
# deploy-by-hand.zsh set RELEASE_BY_HAND after they load this file, which
# clears it, so that no login profile can carry it into the daily job.
RELEASE_BY_HAND=""

release_hold_check() {
    local label="$1"
    local file="${WARP_HOME:-}/.release-hold"
    [[ -e "$file" || -L "$file" ]] || return 0
    [[ -z "$RELEASE_BY_HAND" ]] || return 0
    builder_message "error: ${label} does not start: the release is held by ${file} ($(head -c 500 -- "$file" 2>/dev/null || print -r -- 'its text cannot be read')). Nothing more is migrated or deployed by this run. Go on by hand, or take the hold away and resume."
    return 75
}
