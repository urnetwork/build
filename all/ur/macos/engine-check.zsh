#!/usr/bin/env zsh
# engine-check.zsh [-from <folder>] [-model gemma-4-e4b] : does the release's local engine run on this Mac, and how fast? It lies
# in the folder that build/all/engine-check.sh makes, and writes engine-check-darwin-<arch>.txt beside itself: yes or no first.
#
# A Mac with an Intel processor checks the build for Intel. One with Apple silicon checks its own, then the one for Intel under
# Rosetta where Rosetta is installed, twice: as Rosetta is, and asked to offer AVX. The line `processors` says what the engine
# was offered, so the two show the path with AVX and the one without. It is never installed here.
#
# ur-engine runs in the App Sandbox with the release's own entitlements, signed ad hoc on this Mac, under an identifier of its
# own, so that its container is not the release's.
#
# exit: 0 every check says yes; 1 one says no; 64 usage
#
# SPDX-License-Identifier: MPL-2.0
emulate -R zsh
setopt err_exit pipe_fail no_unset

here="${0:A:h}"
check_arguments=()
while (( $# )); do
    case "$1" in
        -from | -model)
            [[ -n "${2:-}" ]] || { print -u2 -- "$1 needs a value"; exit 64 }
            check_arguments+=("$1" "$2")
            shift 2
            ;;
        *)
            print -u2 -- "usage: engine-check.zsh [-from <folder>] [-model <name>]"
            exit 64
            ;;
    esac
done

work=$(mktemp -d)
# the downloaded model stays between the checks and goes at the end
files="$HOME/Library/Application Support/ur/_local/engine-check"
trap 'rm -rf "$work" "$files"' EXIT

no_count=0

# engine_check <arch> <name of the result> [<option of enginecheck>...]
engine_check () {
    local arch="$1" out="$here/engine-check-darwin-$2.txt" app="$work/$1/ur-engine.app" code=0
    shift 2
    if [[ ! -d "$app" ]]; then
        mkdir -p "$app/Contents/MacOS"
        sed -e 's/network\.ur\.cli\.engine/network.ur.cli.engine.check/' -e 's/@VERSION_BASE@/1.0/' -e 's/@VERSION_RELEASE@/1/' \
            "$here/ur-engine-Info.plist" > "$app/Contents/Info.plist"
        cp "$here/darwin/$arch/ur-engine" "$app/Contents/MacOS/ur-engine"
        chmod 0755 "$app/Contents/MacOS/ur-engine"
        cp "$here/darwin/$arch"/*.dylib "$app/Contents/MacOS/"
        codesign --force --options runtime --entitlements "$here/ur-engine.entitlements" --sign - "$app"
        cp "$here/darwin/$arch/enginecheck" "$work/$arch/enginecheck"
        chmod 0755 "$work/$arch/enginecheck"
        codesign --force --sign - "$work/$arch/enginecheck"
    fi
    print -r -- ">>> darwin/$arch"
    rm -f "$out"
    "$work/$arch/enginecheck" -engine "$app/Contents/MacOS/ur-engine" -out "$out" -keep "$@" $check_arguments || code=$?
    # a crash writes nothing, and is a no
    [[ -s "$out" ]] || print -r -- "no: the check ended with $code" | tee "$out"
    (( code == 0 )) || no_count=$(( no_count + 1 ))
    print -r -- ">>> $out"
}

# asked of the kernel: a shell that itself runs under Rosetta calls the Mac x86_64
if [[ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" == 1 ]]; then
    engine_check arm64 arm64
    if arch -x86_64 /usr/bin/true 2>/dev/null; then
        engine_check amd64 amd64-rosetta
        export ROSETTA_ADVERTISE_AVX=1
        engine_check amd64 amd64-rosetta-avx -env ROSETTA_ADVERTISE_AVX=1
    else
        print -r -- "darwin/amd64 is not checked: this Mac has no Rosetta"
    fi
else
    engine_check amd64 amd64
fi
(( no_count == 0 ))
