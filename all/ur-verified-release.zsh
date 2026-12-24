# Sourced by ur-channels.zsh and ur-cloud-publish.zsh: the one place where build checks a published release of ur
# (owner decision 1149). It has no check of its own: `ur release verify` asks both of the release's signatures, as
# `ur update` does, with the keys that ur carries.
#
#   ur_verified_release <release-directory> <new-directory> [<file>...]
#
# <release-directory> is what `ur release fetch <release-directory> [<file>...]` wrote from
# github.com/urnetwork/sidecar/releases. Its SHA256SUMS with the signatures, and each <file>, are copied to
# <new-directory>, and the copies are checked, so what was verified is what the caller reads. It fails, with the
# reason on stderr, when ur refuses the release, or when a <file> is missing or not in the signed sums.
#
# UR names the ur program (default: ur on PATH).
#
# SPDX-License-Identifier: MPL-2.0

ur_verified_release () {
    emulate -L zsh
    setopt pipe_fail no_unset
    local release="$1" verified="$2" program="${UR:-ur}" name report
    shift 2
    [[ -s "$release/SHA256SUMS" ]] || {
        print -u2 -- "$release holds no SHA256SUMS: fetch the published release with ur release fetch"
        return 1
    }
    command -v -- "$program" > /dev/null || {
        print -u2 -- "there is no $program program to check the release with: install ur, or name one in UR"
        return 1
    }
    mkdir -- "$verified" || return 1
    # ur itself says which signatures it needs
    for name in "$release"/SHA256SUMS*(N:t) "$@"; do
        [[ -f "$release/$name" && ! -L "$release/$name" ]] || {
            print -u2 -- "$release holds no $name"
            return 1
        }
        cp -- "$release/$name" "$verified/$name" || return 1
    done
    report=$("$program" release verify "$verified") || {
        print -u2 -- "$program release verify refuses $release"
        return 1
    }
    # a file the sums do not list is not refused there, only not called good
    for name in "$@"; do
        print -r -- "$report" | grep -qxF -- "$name: good" || {
            print -u2 -- "the release's signed SHA256SUMS lists no $name"
            return 1
        }
    done
}
