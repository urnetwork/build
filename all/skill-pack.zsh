# Sourced by the release entrypoint (run.sh), never run on its own.
#
# The skill pack: the library of public skills that agents search on the device
# (sidecar DESIGN-COMPUTE §60.4), made of SkillHub by sidecar's cmd/skillpack.
# This is the release's skill-pack stage, and the run that makes a pack and
# nothing else (BUILD_SKILL_PACK_ONLY=1): the way to withdraw a skill in a
# hurry, or to accept a change that is held.
#
# Nothing is published here. The pack goes to the release Mac as one file,
# urnetwork-skill-pack-<version>.zip, an asset of the release. There the owner
# signs and publishes it (factury/release, go run . skill-pack). Until then the
# pack in force stays, and every release makes the next one again.
#
# skill-pack/ in this repository is what the tool keeps between builds:
#
#   standing.json   the names and digests of the pack in force, and its counter
#   verdicts.json   what the scan said of each skill, by its digest. A person
#                   who has read a flagged one lets it in with a date in
#                   "cleared"
#   withdrawn.txt   the skills that must go. Only a person writes it
#
# The stage commits the first two. It takes note of a published pack by itself,
# from what is served.
SKILL_PACK_SOURCE=https://github.com/NVlabs/Skill2Env
SKILL_PACK_PUBLISHED=https://apt.ur.io/skills/pack/v1
SKILL_PACK_STATE_FILES=(skill-pack/standing.json skill-pack/verdicts.json)
# How many characters of the tool's report go into a message. Slack drops one
# whose text is over 3000.
SKILL_PACK_REPORT_LENGTH=2400

# skill_pack_fetch DIR: the newest commit of SkillHub's repository, with its
# SkillHub folder alone. Asked for as anybody could: with none of this machine's
# git settings, keys or logins.
skill_pack_fetch () {
    local -x GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=0 GIT_TERMINAL_PROMPT=0
    # a connection that stalls for two minutes ends
    local -a stall=(-c http.lowSpeedLimit=1000 -c http.lowSpeedTime=120)
    git "${stall[@]}" clone --quiet --depth 1 --filter=blob:none --sparse -- "$SKILL_PACK_SOURCE" "$1" &&
        git "${stall[@]}" -C "$1" sparse-checkout set SkillHub
}

# skill_pack_note_published TOOL STATE WORK: writes the pack that is served into
# STATE's standing.json, unless it is there already. Its own catalog says what it
# holds, checked against the statement. The signatures are the release Mac's to
# check: this only decides what the next pack is compared with.
skill_pack_note_published () {
    local tool="$1" state="$2" work="$3" code statement counter noted=0 text
    code=$(curl -s -S --max-time 60 -o "$work/latest.json" -w '%{http_code}' \
        "$SKILL_PACK_PUBLISHED/latest.json?fresh=$(date +%s)") || return $?
    case "$code" in
        200) ;;
        # nothing is published yet
        403 | 404) return 0 ;;
        *) print -u2 -- "$SKILL_PACK_PUBLISHED/latest.json: HTTP $code"; return 1 ;;
    esac
    # the statement is a line that names it, and a line of JSON
    statement=$(jq -er '.statement | split("\n")[1]' "$work/latest.json") &&
        counter=$(jq -er '.counter | numbers' <<< "$statement") &&
        text=$(jq -er '.files[] | select(.kind == "text") | .sha256 | strings' <<< "$statement") || return $?
    if [[ -s "$state/standing.json" ]]; then
        noted=$(jq -er '.counter | numbers' "$state/standing.json") || return $?
    fi
    (( noted < counter )) || return 0
    [[ "$text" =~ '^[0-9a-f]{64}$' ]] &&
        curl -s -S --fail --max-time 600 -o "$work/text.zip" "$SKILL_PACK_PUBLISHED/$text" || return 1
    if [[ "$(shasum -a 256 "$work/text.zip" | awk '{print $1}')" != "$text" ]]; then
        print -u2 -- "$SKILL_PACK_PUBLISHED/$text serves another file"
        return 1
    fi
    mkdir -- "$work/in-force" || return $?
    (setopt pipefail
        unzip -p "$work/text.zip" catalog.json |
            jq -e '{format, counter, commit, skills: [.skills[] | {name, digest}]}' > "$work/in-force/standing.json") || return $?
    "$tool" published -state "$state" -out "$work/in-force" || return $?
    print -r -- "skill pack $counter is in force, and is noted in skill-pack/standing.json"
}

# skill_pack_keep_state FROM: commits what changed of the tool's state and pushes
# it to main, where a person's change to the same file stays. When it can't
# commit, the checkout is as it was. When it can't push, the commit goes to main
# with the next one.
skill_pack_keep_state () (
    local from="$1" file
    local -a files
    cd "$BUILD_HOME" || return $?
    for file in "${SKILL_PACK_STATE_FILES[@]}"; do
        [[ ! -e "$from/${file:t}" ]] || files+=("$file")
    done
    if ! cp -- "${(@)files/#skill-pack/$from}" skill-pack/ || ! git add -- "${files[@]}"; then
        print -u2 -- 'skill-pack/ could not be written'
    elif git diff --cached --quiet -- "${files[@]}"; then
        return 0
    elif git commit --quiet -m "${EXTERNAL_WARP_VERSION} skill pack state" -- "${files[@]}"; then
        git_push_generated_paths --main-wins "${files[@]}"
        return $?
    fi
    git reset --quiet -- skill-pack
    git checkout --quiet HEAD -- skill-pack
    git clean -qfd -- skill-pack
    return 1
)

# refresh_skill_pack: makes the next pack, for the release Mac to sign. It never
# stops a release: when something fails, or the change is held for a person, no
# pack is made, the one in force stays, and the message says why.
#
# The tool holds a change that is too large, and the first pack (sidecar
# skillpack/change.go). SKILL_PACK_ACCEPT=<change id>, set for one run, makes the
# held pack anyway. The id is of that one change from the pack in force, so
# the value accepts nothing later.
#
# SKILL_PACK_RESULT is then made, same, held or failed, and SKILL_PACK_FILE the
# made pack.
refresh_skill_pack () {
    local out="${BUILD_OUT:-$BUILD_HOME/out}/skill-pack"
    local accept="${SKILL_PACK_ACCEPT:-}"
    local checkpoint work tool commit said='' why='' change='' note='' code=1
    local -a older
    SKILL_PACK_RESULT=failed
    SKILL_PACK_FILE=''
    mkdir -p -- "$out" || return $?
    out=$(cd "$out" && pwd -P) || return $?
    checkpoint="$out/release-$WARP_VERSION"
    # an attempt that was cut off left it
    rm -rf -- "$checkpoint" || return $?
    older=("$out"/release-*(N/om))
    (( ${#older} < 4 )) || rm -rf -- "${(@)older[4,-1]}" || return $?
    mkdir -- "$checkpoint" || return $?
    work=$(mktemp -d "$out/refresh.XXXXXXXX") || return $?
    tool="$work/skillpack"
    if ! cp -R -- "$BUILD_HOME/skill-pack" "$work/state"; then
        why='skill-pack/ could not be read'
    elif ! skill_pack_fetch "$work/source" || ! commit=$(git -C "$work/source" rev-parse --verify HEAD); then
        why="$SKILL_PACK_SOURCE could not be fetched (errors above)"
    elif ! (cd "$BUILD_HOME/sidecar${GO_MOD_SUFFIX:-}" &&
            GOWORK=off GOFLAGS= CGO_ENABLED=0 go build -trimpath -o "$tool" ./cmd/skillpack); then
        why='cmd/skillpack did not build from the selected sidecar (errors above)'
    elif ! skill_pack_note_published "$tool" "$work/state" "$work"; then
        why="the pack in force at $SKILL_PACK_PUBLISHED could not be read (errors above)"
    else
        local -a build=("$tool" build -source "$work/source/SkillHub" -commit "$commit" -state "$work/state" -out "$work/pack")
        said=$("${build[@]}" 2> "$work/errors.txt") && code=0 || code=$?
        if [[ "$code" = 4 && -n "$accept" ]]; then
            said=$("${build[@]}" -accept "$accept" 2> "$work/errors.txt") && code=0 || code=$?
            if [[ "$code" = 0 ]]; then
                note=" SKILL_PACK_ACCEPT=${accept} accepted this change, which was held."
            else
                note=" SKILL_PACK_ACCEPT=${accept} names another change."
            fi
        fi
        cat -- "$work/errors.txt" >&2
        change=$(print -r -- "$said" | sed -n 's/^To accept this change and no other: -accept \([0-9a-f]*\)$/\1/p')
        # the last lines are for somebody who runs the tool by hand
        said=$(print -r -- "$said" | sed '/^To accept this change and no other: /d; /^  the statement to sign: /d')
        said="${said[1,$SKILL_PACK_REPORT_LENGTH]}"
        case "$code" in
            0)
                SKILL_PACK_FILE="$checkpoint/urnetwork-skill-pack-${EXTERNAL_WARP_VERSION}.zip"
                if (cd "$work/pack" && zip -q -X -D -r "$SKILL_PACK_FILE" .); then
                    SKILL_PACK_RESULT=made
                else
                    rm -f -- "$SKILL_PACK_FILE"
                    SKILL_PACK_FILE=''
                    why='the made pack could not be put into one file (errors above)'
                fi
                ;;
            3) SKILL_PACK_RESULT=same ;;
            4) SKILL_PACK_RESULT=held ;;
            *)
                why=$(tail -n 1 -- "$work/errors.txt") || why=''
                why="${why:-cmd/skillpack failed ($code)}"
                ;;
        esac
        if [[ "$SKILL_PACK_RESULT" != failed ]] && ! skill_pack_keep_state "$work/state"; then
            note+=" What the scan said was not pushed to main (errors above)."
        fi
    fi
    rm -rf -- "$work"
    case "$SKILL_PACK_RESULT" in
        made) said="${said}${note}"$'\n'"To sign and publish it, on the release Mac: \`go run . skill-pack\` (factury/release)" ;;
        same) said+="$note" ;;
        held) said="warning: ${said}${note}"$'\n'"To make it anyway, run once with SKILL_PACK_ACCEPT=${change}, and with BUILD_SKILL_PACK_ONLY=1 for the pack alone" ;;
        failed) said="warning: not made, so the one in force stays: ${why}" ;;
    esac
    print -r -- "$said" > "$checkpoint/summary.txt" || return $?
    builder_message "skill pack for \`${EXTERNAL_WARP_VERSION}\`: ${said}"
    # Slack may be down
    return 0
}

# A run that makes a skill pack from the main checkouts the pulls have just
# updated, then stops: no version is staged, no draft release or checkpoint
# journal is written, and a held change or a failure fails the run. No release
# carries its pack, so the message says how the release Mac gets it.
skill_pack_only () {
    # a time, which never names a release
    WARP_VERSION=$(date -u +%Y%m%dT%H%M%SZ) || return $?
    export WARP_VERSION
    export EXTERNAL_WARP_VERSION="$WARP_VERSION"
    # the unversioned main checkout; a release rewrites module paths later
    GO_MOD_SUFFIX=''
    # apart from the release's synced BUILD_OUT
    export BUILD_OUT="$BUILD_HOME/out-skill-pack"
    refresh_skill_pack || return $?
    case "$SKILL_PACK_RESULT" in
        made) builder_message "no release carries this skill pack: copy \`${SKILL_PACK_FILE}\` from the build machine to the release Mac, and name it there with \`--pack\`" ;;
        same) ;;
        *) return 1 ;;
    esac
    # Slack may be down
    return 0
}
