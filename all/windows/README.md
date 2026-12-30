# Windows build environment — options & decision

The Windows MSI must be built on Windows (MSBuild + WDK + CMake + WiX). The build host is
an **Apple-Silicon Mac**. This doc records what does and doesn't work for running
that Windows build environment from the Mac, and how it wires into `../run.sh`.

Key fact that shrinks the problem: we only need **one ARM64 Windows VM**. It
cross-builds *both* the arm64 and x64 MSIs (WDK + MSVC target both from an ARM
host), and Apple Silicon can **hardware-accelerate an ARM Windows guest** (single
level of virtualization via Hypervisor.framework — not nested virt). So the whole
question is "how do we run/automate one accelerated ARM Windows VM on the Mac."

## Option 1 — dockur/windows (Docker) ❌ ruled out

[dockur/windows](https://github.com/dockur/windows) runs Windows in a QEMU VM
*inside* a Docker container and requires **`/dev/kvm`**. That means nested
virtualization, and **Docker Desktop for Mac does not expose `/dev/kvm`**
(verified: dockur's own docs + [issue #851](https://github.com/dockur/windows/issues/851)
— `error gathering device information while adding custom device '/dev/kvm': no such file or directory`).

The only macOS path to `/dev/kvm` is Apple's newer **`container`** runtime (not
Docker Desktop) on **M3+ / macOS 15+** with a KVM-enabled kernel
([apple/container](https://github.com/apple/container/blob/main/docs/container-machine.md)).
That's unproven for a Windows-in-QEMU-in-container stack and hardware-gated, so
it's not a foundation for the release pipeline. **dockur is out.**

## Option 2 — QEMU + Packer (local, image-as-code) ✅ recommended

QEMU with `-accel hvf` runs an accelerated Windows 11 ARM64 guest on Apple
Silicon (UTM/ACVM are just wrappers around this). [Packer's QEMU
builder](https://developer.hashicorp.com/packer/integrations/hashicorp/qemu/latest/components/builder/qemu)
does headless, `Autounattend.xml`-driven Windows installs and runs on Apple
Silicon.

- **Provision once (Packer):** boot the Win11 ARM64 ISO with an autounattend that
  installs VS Build Tools + WDK + CMake + WiX + OpenSSH Server, then export a `qcow2`.
- **Each release (`build.sh`):** boot that image headless with QEMU (HVF), wait
  for ssh, hand off to the *existing* `windows/app/build.ps1` over ssh, copy the
  MSIs back, shut the VM down.
- **Pros:** fully reproducible (image as code), scriptable, no separate physical
  machine, closest to the "container" ethos.
- **Cons:** must source a Win11 ARM64 ISO; author the autounattend/template;
  QEMU needs virtio drivers for net/storage; the known `qemu-img convert` macOS
  quirk (keep output format == input to avoid the corrupt-image bug).

## Option 3 — UTM (local, prebuilt bundle + utmctl) ✅ simpler alternative

[UTM](https://mac.getutm.app) is a Mac wrapper over QEMU/Virtualization.framework
with a CLI (`utmctl`). Build the ARM Windows VM once in the UTM GUI, then
`utmctl start/stop` it around the existing ssh `build.ps1` flow.

- **Pros:** simplest to stand up; same acceleration; `utmctl` scripts cleanly.
- **Cons:** the VM is a hand-built bundle (less reproducible than Packer); UTM is
  a GUI-oriented tool on the build host.

## Option 4 — status quo: remote ARM Windows VM over ssh

What `run.sh` does today (`WINDOWS_BUILD_HOST`): a hand-maintained ARM Windows
machine reached over ssh. Works, but not reproducible and needs a separate box.

## Decision: Option 2 (QEMU, driven directly) — implemented

We drive QEMU directly, **not** Packer — its qemu builder has no `nvme` disk
option and fights custom `-drive`/`-device`, and the aarch64 device layout needed
real interactive iteration. `windows/app/build.ps1` and the ssh handoff are
unchanged; only the VM lifecycle (boot → wait-for-ssh → shutdown) wraps around it,
replacing the remote `WINDOWS_BUILD_HOST` with a local HVF-accelerated VM.

The proven device model (validated interactively — all **inbox** drivers, no
injection): `ramfb` display + USB keyboard (aarch64 `virt` has no default
GPU/keyboard), an **NVMe** system disk, a `usb-bot` SCSI CD-ROM for the installer,
and `virtio-net` for the NIC — the one driver not inbox, so `NetKVM` is installed
from the virtio ISO at first logon by the autounattend.

### Source delivery: rsync, not clone

The VM builds the build server's **exact local state**. `build.sh` rsyncs the
whole `BUILD_HOME` (all repos, already on the version branch `run.sh` checked out)
into the VM — conceptually the same as the Linux container's bind mount, but the
VM can't mount a host dir. No clone, no GitHub, no ssh key baked into the image.
`provision.ps1` installs a **pinned cwRsync** (via Chocolatey — it keeps every
version permanently, so the environment is reproducible) and sets OpenSSH's default
shell to `cmd`, so an incoming `rsync --server /cygdrive/c/...` reaches the cygwin
rsync with its path unmangled. Our own ssh calls invoke `powershell -File …`
explicitly, so they're unaffected.

### Files

| File | Role |
|---|---|
| `setup.sh` | **one-time setup + smoke test** — verifies the ISO is 24H2/Pro (see "Windows ISO"), installs Windows unattended, provisions the toolchain, verifies it. Run this first. |
| `preflight.sh` | offline release readiness: requires a readable base image, a current smoke-tested provisioning receipt, the existing SSH key and QEMU firmware; never boots or changes the VM |
| `lib.sh` | shared VM lifecycle (install, boot CoW overlay, boot-in-place, **rsync source in**, ssh/scp, teardown) — sourced by `setup.sh` + `build.sh` |
| `build.sh` | per-release: boot a CoW overlay (VNC 5901 + monitor for diagnosis), enforce the hermetic guest policy, **rsync `BUILD_HOME` in**, deliver the SDK zip, run `build.ps1`, retrieve MSIs, shut down; screendumps to `output/build-fail.ppm` if ssh never comes up |
| `disable-auto-servicing.ps1` | shared provisioning/runtime guard: blocks Windows Update sources and verifies `UsoSvc` + `wuauserv` are disabled and stopped before a build starts |
| `smoke-test.ps1` | run in the VM by `setup.sh`: checks MSVC (ARM64+x64), Windows SDK, WDK, CMake, Go, llvm-mingw (amd64+arm64), WiX, git, **rsync + the `cmd` ssh shell** |
| `packer/http/Autounattend.pkrtpl.xml` | unattended install; bakes the stable ssh key, sets locale, enables OpenSSH, installs NetKVM at first logon |
| `packer/scripts/provision.ps1` | installs VS Build Tools (ARM64+x64, including CMake) + WDK + WiX + git + a pinned cwRsync; sets the `cmd` ssh shell |
| `linux-kvm.sh`, `linux-kvm/Dockerfile`, `packer/x64-guest.sed` | the x64 guest on a Linux host, see "Windows on a Linux host" |

The `packer/` directory name is vestigial — only the autounattend template and
`provision.ps1` are used; there is no Packer build.

### One-time: set up + smoke-test the image

```bash
brew install qemu
# installs Windows unattended, provisions the toolchain, smoke-tests it
# (autogenerates the VM ssh key). The ISO MUST be 24H2 (build 26100) — setup.sh
# verifies this up front and refuses anything else; see "Windows ISO" below.
# Watch on  open vnc://127.0.0.1:5901  (pw windows):
./setup.sh \
  --windows-iso ~/isos/Win11_24H2_English_Arm64.iso \
  --virtio-iso  ~/isos/virtio-win.iso
# re-run just the smoke test on an existing image:   ./setup.sh --skip-build
# reuse a current image or repair a stale one:       ./setup.sh --ensure
# re-provision without reinstalling Windows:         ./setup.sh --reprovision
# leave the VM up to debug over ssh:                 ./setup.sh --skip-build --keep-up
```

`setup.sh` and `build.sh` share `lib.sh`, so a green smoke test means `build.sh`
boots the same working VM.

`--ensure` pairs the reusable image with a private provisioning fingerprint of
the guest policy, provisioning script, smoke contract, and SDK Go version. It
reuses a matching image, but automatically re-provisions an existing image
whose marker is missing or stale. `--skip-build` deliberately performs only the
smoke test; use it when repair is not intended.

Every active QEMU path uses the CPU count resolved by `win_init`. `CPUS`
controls the Windows guest topology and defaults to six; a malformed explicit
value is rejected before QEMU starts. It is deliberately independent of
inherited `GOMAXPROCS`, which budgets host-side Go work. Coupling the two can
silently produce a one-vCPU guest and make the ARM64 link exceed its watchdog.

The Windows guest defaults to 24 GiB of RAM. Set `MEM` in MiB to override it.
On a Linux host (below) the default is 16 GiB.

### Windows on a Linux host

On an x86-64 Linux machine with KVM the same scripts drive an **x64** Windows 11 guest instead of the Mac's ARM64 one: KVM runs only the
host's own architecture. It is opt-in, `WINDOWS_VM_HOST=linux-kvm`; without it (or with `mac`) nothing changes. The guest has the compilers for x64
and arm64 MSIs (only x64 has been built with it so far) from the same `provision.ps1`, `smoke-test.ps1` and unattended install, with a few names
exchanged by `packer/x64-guest.sed`.

Nothing is installed on the host. QEMU, the UEFI firmware and the disk tools are in a container (`linux-kvm/Dockerfile`), which gets `/dev/kvm`,
the folders of its files, no capability, and at most `CPUS` processors and `MEM` + 2 GB of memory. ssh and VNC listen on the host's
loopback only. The host needs docker, `/dev/kvm`, and `ssh`, `nc`, `rsync`, `go`, `shasum`; the user needs docker's access, not the `kvm` group.

```bash
export WINDOWS_VM_HOST=linux-kvm
# only if the defaults do not suit: the disk, the ports, and the size of the VM
export IMAGE=~/windows-vm/windows-x64.qcow2 SSH_KEY=~/windows-vm/.ssh/id_ed25519
export SSH_PORT=2322 WIN_VNC_PORT=5931 CPUS=6 MEM=14336

# once: 2 h 15 min on a busy machine with the image on a USB disk
./setup.sh --windows-iso ~/isos/Win11_26H2_English_x64.iso --virtio-iso ~/isos/virtio-win-0.1.285.iso
```

- **The ISO** is "Windows 11 (multi-edition ISO for x64 devices)", English, from Microsoft's download page, which also prints its SHA-256. The
  page gives 26H2 (build 26300) and no 24H2, so this path requires 26300 where the Mac requires 26100; the ARM64 hang below is not seen with it.
- The first install of the OpenSSH server downloads it from Windows Update, 47 minutes here. The screen shows its progress bar.
- No product key is used, and activation is the operator's call, as below.
- The sdk's cgo module needs `operator-core`, `proxy` and `userwireguard` beside it, so this path stages and copies them as well.

### Per release (automatic)

`build/all/build-windows.sh` (run.sh's windows build part, which also runs
standalone on the local branches as-is) calls `build.sh` with
`OUT_DIR`/`VERSION`/`SDK_VERSION` (and the exported `BUILD_HOME`). The cgo SDK
builds in the VM (`windows/build-sdk.ps1`), then the MSIs.
Release builds retain the default `amd64,arm64` plan. A focused caller may set
`WINDOWS_BUILD_ARCHITECTURES=amd64` or `arm64`; the selector limits the SDK,
dependency preparation, solution restore/build, and resulting MSI rather than
discarding an unused artifact after a dual build. Only a caller whose separate
unit harness already ran the build contracts may also set
`WINDOWS_BUILD_SKIP_CONTRACT_TESTS=1`.
It boots a copy-on-write overlay of the image (base stays pristine) and rsyncs
the build home in, so releases build the exact local state. MSIs are uploaded
to the GitHub release; **Store submission is manual.**

The release VM is headless but not blind: watch it live on
`open vnc://127.0.0.1:5901` (pw `windows`), and if ssh never comes up the
last screen is saved to `output/build-fail.ppm` and the log prints the final
ssh error — `Connection refused`/timeout means the guest (or sshd) never came
up; `Permission denied` means `all/windows/.ssh/id_ed25519` doesn't match the
key baked into the image (regenerate the image with `setup.sh`, or restore the
original keypair). All VM ssh is BatchMode/publickey-only, so a bad key fails
fast instead of wedging the build on an invisible password prompt.

### First-run tuning (cannot be verified on the macOS host)

aarch64 Windows-on-QEMU is finicky; the knobs most likely to need adjusting:

- **UEFI firmware** paths (`UEFI_CODE` / `UEFI_VARS_TEMPLATE`, default the Homebrew
  qemu paths) — these + the `-cpu`/`-machine` model live in `lib.sh` and must match
  between install (`win_install_image`) and boot (`win_boot_vm`).
- **NetKVM path** in the autounattend's first-logon command must match your
  `virtio-win.iso` layout (`NetKVM\w11\ARM64`) — the only non-inbox driver.
- **edition name** in the unattend (`Windows 11 Pro`) must exist in your ISO.
- **rsync in the VM** — `provision.ps1` pins cwRsync (`$rsyncVersion` via Chocolatey)
  + sets the `cmd` ssh shell; the smoke test flags either if missing. If a build-time
  sync errors on the remote path, confirm cwRsync's cygwin form (`WIN_DIR_UNIX`
  defaults to `/cygdrive/c/build/urnetwork`).

### Windows ISO

Microsoft publishes an official **Windows 11 ARM64 ISO** (Software Download site).
Activation for a private build VM is the operator's call.

**`setup.sh` enforces this — you cannot start an install with the wrong ISO.** The
preflight reads the *real* build number out of the ISO (never its filename) and
refuses anything but **24H2 = build 26100**, before it deletes an existing image
or spends ~40 min installing:

```
>>> checking the Windows ISO (Win11_25H2_English_Arm64_v2.iso)
    build 26200 (25H2); editions: Windows 11 Home, Windows 11 Home Single Language, Windows 11 Pro
ERROR: wrong Windows ISO: ... is build 26200 (25H2), but this VM stack requires build 26100 (24H2).
```

It also verifies the ISO contains the **`Windows 11 Pro`** edition the unattend
installs (`/IMAGE/NAME`) — a missing edition otherwise fails inside Setup,
headless, with no useful signal.

How, and why not something simpler: `sources/idwbinfo.txt` and `cversion.ini` are
**byte-identical** between the 24H2 and 25H2 ARM64 ISOs (verified), so the only
authoritative source is the XML metadata resource of `sources/install.wim` —
located via the WIM header (`rhXmlData` at 0x48) and read directly, no wimlib
needed. See `win_iso_probe` in `lib.sh`.

Overrides, for a deliberate re-test of a newer build (see the hang below):
`WIN_REQUIRED_BUILD=26200 ./setup.sh …`, `WIN_REQUIRED_EDITION='…'`, or
`WINDOWS_ISO_SKIP_CHECK=1` to bypass the gate entirely.

**Use the 24H2 ARM64 ISO, not 25H2.** The **25H2** ARM64 build (e.g.
`Win11_25H2_English_Arm64_v2.iso`) installs its first phase fine but then
**hangs at the firmware splash on the first boot of the installed OS** — the
display freezes on the TianoCore/"Start boot option" screen with a vCPU pinned
and no further disk writes; the install never reaches OOBE or ssh, so
`setup.sh` times out at `win_wait_ssh`. The **24H2** ARM64 build
(`Win11_24H2_English_Arm64.iso`) boots through to the desktop and runs the
FirstLogonCommands (NetKVM + sshd) on the same QEMU/edk2 device layout, so the
image builds. Verified 2026-07-12 by installing both on the identical layout
(edk2 `edk2-aarch64-code.fd`, ramfb + usb-bot CD + NVMe): 25H2 hung at first
boot every time; 24H2 reached the desktop. If a future 25H2/26xx ISO is
required, this first-boot hang must be re-investigated (suspect the edk2/UEFI
handoff or a 25H2 boot-driver expectation) — it is NOT the "press any key to
boot from CD" prompt, which `lib.sh:win_press_any_key` handles.
