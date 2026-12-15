#!/usr/bin/env zsh
# Computes the expected SEV-SNP launch measurements of AWS's enclave image (DESIGN.md §19.11's measurements,
# D-OPS-25; DESIGN-COMPUTE.md §11.3 and D-ENC-22; STORAGE-814's T72). It measures each EC2 shape in
# aws-enclave-shapes.txt for its vCPU count. On shared tenancy the measurement covers AWS's firmware and the
# VM's first state only, so it is reproduced from AWS's reproducible firmware build (github.com/aws/uefi)
# with sev-snp-measure --vmm-type=ec2, as AWS documents. The boot volume is not covered; whether NitroTPM can
# quote it beside SEV-SNP is checked at M8's entry.
#
#   measure.zsh <AWS firmware> <aws-enclave-shapes.txt> <measurements.tsv>
#
# Each output row is <machine type> TAB <vCPU count> TAB <measurement, 96 lowercase hex> TAB <the firmware's
# SHA-256> TAB <the tool, its version and its archive's SHA-256>. This is the input that manifest write's
# -measurements takes.
#
# The tool is pinned by version and digest, as every input of the image pipeline is. sev-snp-measure.lock
# beside this script holds two lines, version=<x.y.z> and sha256=<SHA-256 of its source archive>
# (UR_SEV_SNP_MEASURE_LOCK names another lock). UR_SEV_SNP_MEASURE_ARCHIVE names the archive (.tar.gz), which
# must hash to the lock's digest. It is unpacked into a temporary directory and its sevsnpmeasure.cli runs
# under python3 -I, so nothing on the host's Python path takes part. The lock is the owner's to write after
# reviewing a release of the tool. Until it exists, measuring is refused; a placeholder is never committed.
# Agents cannot fetch the tool or AWS's firmware (QD-025), so only the owner's pipeline runs this.
#
# exit: 0 measured; 1 refused; 64 usage
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt pipe_fail no_unset

measure_die () {
    print -u2 -- "measure: $*"
    exit 1
}

(( $# == 3 )) || { print -u2 -- "usage: measure.zsh <AWS firmware> <aws-enclave-shapes.txt> <measurements.tsv>"; exit 64 }
firmware="${1:A}"
shapes="${2:A}"
output="${3:A}"
script_dir="${0:A:h}"
lock="${UR_SEV_SNP_MEASURE_LOCK:-$script_dir/sev-snp-measure.lock}"
archive="${UR_SEV_SNP_MEASURE_ARCHIVE:-}"

sha256_of () {
    if command -v sha256sum > /dev/null; then
        sha256sum -- "$1" | awk '{ print $1 }'
    else
        shasum -a 256 -- "$1" | awk '{ print $1 }'
    fi
}

[[ -f "$firmware" && -s "$firmware" ]] || measure_die "$firmware is not AWS's firmware image"
[[ -f "$shapes" && -s "$shapes" ]] || measure_die "$shapes lists no shape"
[[ -s "$lock" ]] || measure_die "$lock does not exist: the owner pins sev-snp-measure's version and the SHA-256 of its source archive there before measuring"
lock_version=$(sed -n 's/^version=\([0-9][0-9.]*\)$/\1/p' "$lock")
lock_sha256=$(sed -n 's/^sha256=\([0-9a-f]\{64\}\)$/\1/p' "$lock")
[[ $(grep -c . "$lock") == 2 && -n "$lock_version" && -n "$lock_sha256" ]] ||
    measure_die "$lock must hold exactly version=<x.y.z> and sha256=<64 lowercase hex>"
[[ -n "$archive" && -f "$archive" ]] || measure_die "UR_SEV_SNP_MEASURE_ARCHIVE must name sev-snp-measure $lock_version's source archive"
[[ "$(sha256_of "$archive")" == "$lock_sha256" ]] || measure_die "$archive is not the archive $lock pins"
firmware_sha256=$(sha256_of "$firmware")
[[ "$firmware_sha256" =~ '^[0-9a-f]{64}$' ]] || measure_die "cannot hash $firmware"

work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT
tar -xzf "$archive" -C "$work" || measure_die "cannot unpack $archive"
tool_roots=("$work"/*/sevsnpmeasure/cli.py(N:h:h))
(( ${#tool_roots} == 1 )) || measure_die "$archive does not hold one sevsnpmeasure package"
tool="sev-snp-measure $lock_version sha256:$lock_sha256"

# One row per shape, in the file's order; the manifest sorts them.
rows="$work/measurements.tsv"
: > "$rows"
while IFS= read -r line; do
    [[ -z "${line//[[:space:]]/}" || "$line" == \#* ]] && continue
    fields=(${=line})
    (( ${#fields} == 2 )) && [[ "${fields[1]}" =~ '^[a-z][a-z0-9]*\.[0-9]*[a-z]+$' && "${fields[2]}" =~ '^[1-9][0-9]*$' ]] ||
        measure_die "$shapes: \"$line\" is not a machine type and its vCPU count"
    measurement=$(python3 -I -c 'import sys; sys.path.insert(0, sys.argv[1]); sys.argv = ["sev-snp-measure"] + sys.argv[2:]; from sevsnpmeasure.cli import main; sys.exit(main())' \
        "${tool_roots[1]}" --mode snp --vmm-type ec2 --vcpus "${fields[2]}" --ovmf "$firmware" --output-format hex) ||
        measure_die "sev-snp-measure failed for ${fields[1]}"
    measurement="${(L)measurement}"
    [[ "$measurement" =~ '^[0-9a-f]{96}$' ]] || measure_die "sev-snp-measure printed no 48-byte measurement for ${fields[1]}"
    print -r -- "${fields[1]}"$'\t'"${fields[2]}"$'\t'"$measurement"$'\t'"$firmware_sha256"$'\t'"$tool" >> "$rows"
done < "$shapes"
[[ -s "$rows" ]] || measure_die "$shapes lists no shape"
mkdir -p "${output:h}" && mv -f -- "$rows" "$output" || measure_die "cannot write $output"
print -r -- "measured $(grep -c . "$output") shapes of firmware $firmware_sha256 with $tool"
