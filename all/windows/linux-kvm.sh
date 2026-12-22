# shellcheck shell=bash
# The Windows build VM on an x86-64 Linux host with KVM. lib.sh sources this for WINDOWS_VM_HOST=linux-kvm; what follows
# replaces the parts of lib.sh that are the Mac's: QEMU runs in a container that is given /dev/kvm and nothing else, and the
# guest is x64 (KVM runs only the host's own architecture). Everything done inside the guest is the Mac path's: the same
# unattended install, provision.ps1 and smoke-test.ps1, with the few names in packer/x64-guest.sed exchanged.
# SPDX-License-Identifier: MPL-2.0

WIN_GUEST_GOARCH=amd64
WIN_PROVISION_EXTRA_INPUT=packer/x64-guest.sed
WIN_LINUX_HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
IMAGE="${IMAGE:-$WIN_LINUX_HERE/output/windows-x64.qcow2}"
UEFI_CODE="${UEFI_CODE:-$(dirname "$IMAGE")/OVMF_CODE_4M.fd}"
UEFI_VARS_TEMPLATE="${UEFI_VARS_TEMPLATE:-$(dirname "$IMAGE")/OVMF_VARS_4M.fd}"
MEM="${MEM:-16384}"
WIN_VNC_PORT="${WIN_VNC_PORT:-5901}"
# The release Microsoft's download page gives for x64, and the one this path was tested with.
WIN_REQUIRED_BUILD="${WIN_REQUIRED_BUILD:-26300}"
WIN_QEMU_IMAGE="${WIN_QEMU_IMAGE:-urnetwork-windows-vm}"
WIN_QEMU_CONTAINER="${WIN_QEMU_CONTAINER:-urnetwork-windows-vm}"

# Run a tool of the container on files at their own paths. Args: DIR[:ro]... -- COMMAND...
win_container() {
  local volumes=()
  while [ "$1" != -- ]; do volumes+=(-v "${1%:ro}:$1"); shift; done
  shift
  docker run --rm --network none --user "$(id -u):$(id -g)" --cap-drop ALL "${volumes[@]}" "$WIN_QEMU_IMAGE" "$@"
}

win_require_host_tools() {
  win_require_tools docker ssh scp ssh-keygen nc rsync timeout go shasum || return
  # the container is given the device and its group, so this user needs docker's access and no other
  if [ ! -c /dev/kvm ]; then
    echo "  missing: /dev/kvm (turn virtualization on in the firmware, and load the kvm module)" >&2
    return 1
  fi
  docker build -q -t "$WIN_QEMU_IMAGE" "$WIN_LINUX_HERE/linux-kvm" >/dev/null || return
  mkdir -p "$(dirname "$IMAGE")"
  if [ ! -f "$UEFI_CODE" ] || [ ! -f "$UEFI_VARS_TEMPLATE" ]; then
    win_container "$(dirname "$UEFI_CODE")" -- cp /usr/share/OVMF/OVMF_CODE_4M.fd "$UEFI_CODE" &&
      win_container "$(dirname "$UEFI_VARS_TEMPLATE")" -- cp /usr/share/OVMF/OVMF_VARS_4M.fd "$UEFI_VARS_TEMPLATE"
  fi
}

win_guest_file() { sed -f "$WIN_LINUX_HERE/packer/x64-guest.sed" "$1"; }

# Write the x64 form of a guest file into the run dir and echo its path. A new name of the ARM64 guest that the sed file does
# not know stops here, rather than as a broken download inside the guest.
win_render_guest_file() {
  local out="$WIN_RUN_DIR/${1##*/}"
  win_guest_file "$1" > "$out" || return
  if grep -nE '(windows[-/]arm64|aarch64\.zip|-arm64\.exe|processorArchitecture="arm64")' "$out" >&2; then
    echo "packer/x64-guest.sed leaves an ARM64 guest name in $1" >&2
    return 1
  fi
  echo "$out"
}

win_scp_to() {
  local source="$1"
  case "$source" in
    */provision.ps1|*/smoke-test.ps1) source="$(win_render_guest_file "$1")" || return ;;
  esac
  scp -i "$SSH_KEY" -P "$SSH_PORT" "${WIN_SSH_OPTS[@]}" "$source" "builder@127.0.0.1:$2"
}

win_make_autounattend_iso() {  # -> echoes the iso path
  local out="$WIN_RUN_DIR/autounattend.iso" stage="$WIN_RUN_DIR/unattend" rendered
  mkdir -p "$stage"
  rendered="$(win_render_guest_file "$WIN_HERE/packer/http/Autounattend.pkrtpl.xml")" || return
  sed "s|\${ssh_public_key}|$(cat "$SSH_KEY.pub")|g" "$rendered" > "$stage/autounattend.xml"
  win_container "$WIN_RUN_DIR" -- xorriso -report_about WARNING -as mkisofs -J -r -V AUTOUNATTEND -o "$out" "$stage" >&2 || return
  echo "$out"
}

# Windows media is UDF, which the host would have to mount; the container reads the image's own list instead.
win_iso_probe() {  # win_iso_probe ISO
  local iso="$1" work info
  WIN_ISO_BUILD=""
  WIN_ISO_EDITIONS=""
  work="$(mktemp -d)" || return 1
  info="$(win_container "$(dirname "$iso"):ro" "$work" -- sh -c \
    'cd "$2" && 7z e -y "$1" sources/install.wim sources/install.esd >/dev/null; wiminfo install.*' _ "$iso" "$work")"
  rm -rf "${work:?}"
  if ! printf '%s\n' "$info" | grep -qE '^Architecture: +x86_64$'; then
    echo "$iso is not x64 Windows media" >&2
    return 1
  fi
  WIN_ISO_BUILD="$(printf '%s\n' "$info" | sed -nE 's/^Build: +([0-9]+)$/\1/p' | head -1)"
  # setup.sh consumes this global after sourcing lib.sh.
  # shellcheck disable=SC2034
  WIN_ISO_EDITIONS="$(printf '%s\n' "$info" | sed -nE 's/^Name: +(.*)$/\1/p' | sort -u)"
  [ -n "$WIN_ISO_BUILD" ]
}

# Start QEMU in its container on the disk $1; the rest are more QEMU arguments. The container sees /dev/kvm, the folders of the
# files it is given, and a network of its own; ssh and VNC are published on this host's loopback alone. The docker client is
# WIN_QEMU_PID: it ends with QEMU, and passes a TERM on. cache=unsafe ignores the guest's flushes, which take most of the time
# on a slow disk: a crash of the host can cost the image, which setup.sh makes again, or an overlay, which is thrown away.
win_start_qemu() {
  local disk="$1" file volumes=() argument
  shift
  # a second VM would find its ports taken, and ssh would then reach the first one
  if docker container inspect "$WIN_QEMU_CONTAINER" >/dev/null 2>&1; then
    echo "the VM $WIN_QEMU_CONTAINER is up already; wait for it to shut down" >&2
    return 1
  fi
  for file in "$IMAGE" "$disk" "$UEFI_CODE" "$WIN_RUN_DIR/x"; do volumes+=(-v "$(dirname "$file"):$(dirname "$file")"); done
  for argument in "$@"; do
    case "$argument" in *,file=/*.iso) file="${argument##*,file=}"; volumes+=(-v "$(dirname "$file"):$(dirname "$file")") ;; esac
  done
  mapfile -t volumes < <(printf '%s\n' "${volumes[@]}" | grep -vx -- -v | sort -u | sed 's/^/--volume=/')
  WIN_MON_SOCK="$WIN_RUN_DIR/mon.sock"
  cp "$UEFI_VARS_TEMPLATE" "$WIN_RUN_DIR/efivars.fd"
  docker run --rm --init --name "$WIN_QEMU_CONTAINER" --device /dev/kvm \
    --user "$(id -u):$(id -g)" --group-add "$(stat -c %g /dev/kvm)" --cap-drop ALL --security-opt no-new-privileges \
    --cpus "$CPUS" --memory "$((MEM + 2048))m" "${volumes[@]}" \
    -p "127.0.0.1:$SSH_PORT:2222" -p "127.0.0.1:$WIN_VNC_PORT:5901" "$WIN_QEMU_IMAGE" \
    qemu-system-x86_64 \
    -machine q35,accel=kvm,smm=off -smp "$CPUS" -m "$MEM" \
    -cpu host,hv-relaxed,hv-vapic,hv-spinlocks=0x1fff,hv-time,hv-vpindex,hv-synic,hv-stimer,hv-frequencies \
    -rtc base=localtime -global kvm-pit.lost_tick_policy=discard \
    -drive if=pflash,format=raw,readonly=on,file="$UEFI_CODE" \
    -drive if=pflash,format=raw,file="$WIN_RUN_DIR/efivars.fd" \
    -vga std -device qemu-xhci -device usb-kbd -device usb-tablet \
    -device nvme,drive=sysdisk,serial=urnvme \
    -drive if=none,id=sysdisk,file="$disk",format=qcow2,cache=unsafe,discard=unmap \
    -device virtio-net-pci,netdev=net0 \
    -netdev "user,id=net0,hostfwd=tcp::2222-:22" \
    -object secret,id=vncpw,data=windows -vnc 0.0.0.0:1,password-secret=vncpw \
    -monitor "unix:$WIN_MON_SOCK,server,nowait" -serial null "$@" </dev/null &
  WIN_QEMU_PID=$!
}

# One-time: install Windows unattended into $IMAGE. Args: WINDOWS_ISO VIRTIO_ISO. Leaves the VM running for provisioning.
win_install_image() {
  local wiso viso unattend
  wiso="$(readlink -f "$1")"
  viso="$(readlink -f "$2")"
  WIN_RUN_DIR="$(mktemp -d)"
  rm -f "$IMAGE"
  win_container "$(dirname "$IMAGE")" -- qemu-img create -f qcow2 "$IMAGE" "$DISK_SIZE" >/dev/null
  unattend="$(win_make_autounattend_iso)" || return

  echo ">>> booting the unattended Windows install (headless; watch vnc://127.0.0.1:$WIN_VNC_PORT, password 'windows')"
  win_start_qemu "$IMAGE" \
    -device ide-cd,drive=installcd,bus=ide.0 -drive if=none,id=installcd,media=cdrom,readonly=on,file="$wiso" \
    -device ide-cd,drive=unattendcd,bus=ide.1 -drive if=none,id=unattendcd,media=cdrom,readonly=on,file="$unattend" \
    -device ide-cd,drive=virtiocd,bus=ide.2 -drive if=none,id=virtiocd,media=cdrom,readonly=on,file="$viso"
  ( for _ in $(seq 1 60); do [ -S "$WIN_MON_SOCK" ] && break; sleep 1; done; win_press_any_key "$WIN_MON_SOCK" ) &

  echo ">>> waiting for the unattended install to finish (install + OOBE + first logon; can take a while)"
  if ! win_wait_ssh 2160; then
    mkdir -p "$WIN_HERE/output"
    win_mon "$WIN_MON_SOCK" "screendump $WIN_RUN_DIR/install-fail.ppm"
    cp "$WIN_RUN_DIR/install-fail.ppm" "$WIN_HERE/output/" 2>/dev/null
    echo "install did not come up; last screen saved to $WIN_HERE/output/install-fail.ppm" >&2
    return 1
  fi
  echo ">>> install up (leaving the VM running for provisioning)"
}

# Boot a copy-on-write overlay of the installed $IMAGE headless.
win_boot_vm() {
  WIN_RUN_DIR="$(mktemp -d)"
  win_container "$(dirname "$IMAGE"):ro" "$WIN_RUN_DIR" -- \
    qemu-img create -f qcow2 -F qcow2 -b "$IMAGE" "$WIN_RUN_DIR/overlay.qcow2" >/dev/null
  win_start_qemu "$WIN_RUN_DIR/overlay.qcow2"
}

# Boot the installed base image READ-WRITE (no overlay) to modify it in place.
win_boot_image_rw() {
  WIN_RUN_DIR="$(mktemp -d)"
  win_start_qemu "$IMAGE"
}
