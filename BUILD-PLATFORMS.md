<!-- SPDX-License-Identifier: MPL-2.0 -->
# Building local versions on the target platforms

The `build/all/build-*.sh` scripts build the Linux, Windows, and Android
(F-Droid) apps. They normally build whatever is staged under `BUILD_HOME`
(the release copies `run.sh` checks out). This doc covers using them to build a
**local version from your working tree** — including uncommitted changes — so you
can verify a build on each platform before committing.

> **Host:** the build repo is intended to run on a macOS host with an **Apple
> M1** chip. **M3** is a next target. (Apple M4 currently hits an "invalid
> instruction" error under Docker's Apple virtualization framework — see the
> `build-fdroid.sh` FIXME and https://github.com/golang/go/issues/71434.)

| Platform | Script | Toolchain (macOS host) | Output |
|---|---|---|---|
| Linux | `build-linux.sh` | zig (cgo cross) + Docker (Ubuntu 22.04 daemon / 24.04 GUI) | `*.deb`, `*.install.tar.gz`, `*.rpm`, `*.pkg.tar.zst`, `*.AppImage` (amd64, arm64) |
| Windows | `build-windows.sh` | QEMU/HVF Windows VM | `*.msi` (x64, arm64) |
| Android (F-Droid) | `build-fdroid.sh` | Docker (F-Droid buildserver) | github/ungoogle `*.apk` |
| OpenWrt | `openwrt/scripts/build-release.sh` | Go (static cross-builds) + Docker (`apk mkpkg`) | `urnetwork_<v>_<arch>.apk`, `urnetwork_<v>_<arch>.ipk`, `urnetwork-openwrt-<v>-linux-<goarch>.tar.gz` |

For the iOS/macOS xcframework and the Play-store Android aar (the gomobile
bindings, not covered by a `build-*.sh`), see `sdk/build/` — `make build_apple`
and `make build_android` build them from the working tree directly (their
`sdk/build/go.mod` already `replace`s sdk/connect/glog/quic-go with the local repos).

For the pipeline internals (VM/container plumbing, store submission), see
`build/all/DESKTOP_BUILD.md`.

## Local-repo staging (the shared mechanism)

> ### ⚠️ When testing, always build the LOCAL repos — never the copies under `build/`.
>
> **Staging is a no-op unless you set `SRC_HOME` (or `SRC_<REPO>`).** A bare
> `./build-linux.sh` / `./build-windows.sh` therefore builds
> `$BUILD_HOME/<repo>`, the release-staged checkout, which contains only
> **committed** code — it silently misses every uncommitted change, and nothing
> in the output says so. Use:
>
> ```sh
> SRC_HOME=$HOME/urnetwork EXTERNAL_WARP_VERSION=0.0.0-0 ./build-linux.sh
> ```
>
> or simply run the app repo's own `<app>/build.sh`, which sets `SRC_HOME` for
> you and is the preferred entry point for a smoketest.
>
> How it bites: uncommitted files are absent from the staged tree, so the build
> fails on something that plainly exists in your working copy — e.g. Linux's
> "the linux repo is missing packaging scripts", which are right there in
> `linux/packaging/`. `build-linux.sh` now preflights that case and prints the
> exact command; `build-windows.sh` announces which tree it is about to build.

> ### ⚠️ Never run two desktop builds at once.
>
> They share `OUT_DIR` (`<app>/out/smoketest`) and clear stale artifacts at
> start, so the second run **deletes the first run's finished artifacts
> mid-flight**. The victim then fails its own
> `expected artifact missing after the <arch> build` assertion — which reads
> like a packaging bug and is not one. Windows additionally shares a single
> QEMU VM. Check first:
>
> ```sh
> pgrep -f "build-windows.sh|build-linux.sh|build.ps1|qemu"
> ```
>
> Pass a distinct `OUT_DIR=` if two builds genuinely must overlap.

> ### The `build-*.sh` scripts BUILD; they never modify the sources they are given.
>
> `build-linux.sh`, `build-windows.sh` and `build-fdroid.sh` compile the tree
> exactly as handed to them. **No `go mod tidy`, no version stamping, no
> regeneration.** Source preparation happens *before* the build — in `run.sh`'s
> version staging, or by you — so an artifact always corresponds to the tree it
> was built from, and a build can never silently move a dependency.
>
> The one thing that bites: `sdk/cgo/go.sum` is git-ignored and generated, so a
> standalone build from a fresh checkout may not have it. Both desktop scripts
> now **check and fail** with the command to run rather than running it:
>
> ```sh
> (cd $BUILD_HOME/sdk/cgo && go mod tidy)
> ```
>
> **Review that diff before keeping it.** A tidy on this module does not merely
> add a missing require — it upgrades indirect dependencies across the crypto
> and networking stack (quic-go, gvisor, `x/crypto`, `x/net`, `x/sys`, pion/*).
> That is a deliberate decision, not build housekeeping. Windows fails this the
> hard way if unprepared: the check is on the host side, because inside the VM
> the same problem costs a full rsync plus a Go build before surfacing as
> `go: updates to go.mod needed` / `go build failed for windows/amd64`.
>
> (Staging the cgo SDK zip into `linux/app/third_party/urnetwork-sdk/` is not an
> exception to this rule — that path is a build input, git-ignored and excluded
> from the staging rsync, not source.)

Each `build-*.sh` builds from `$BUILD_HOME/{sdk,connect,glog,quic-go,sidecar,<app>}`. To build
your local working tree instead, point the script at your repos and it rsyncs
them into `BUILD_HOME` first (via `build/all/stage-local-repos.sh`). Set either:

- **`SRC_HOME=<monorepo root>`** — stages every needed repo from `$SRC_HOME/<repo>`
  (e.g. `SRC_HOME=/Users/you/urnetwork`), **or**
- **`SRC_<REPO>=<path>`** per repo (e.g. `SRC_SDK=/path/to/sdk`), which overrides
  `SRC_HOME` for that repo.

Each script stages the repos its cgo/aar build's `go.mod` replaces — **`sdk`,
`connect`, `glog`, `quic-go`, `goidenticons`, `operator-core`, `sidecar`, `proxy`, and `userwireguard` (all of them, or the module graph mismatches)** — plus its
app repo (`linux` / `windows` / `android`). Only the source tree is copied;
`.git`, `build/`, `out/`, `node_modules/`, and test binaries are skipped, and the
destination's own build outputs and `.git` are preserved.

Because a locally-staged repo usually isn't on a `v<version>` branch, pass
**`EXTERNAL_WARP_VERSION`** for the Linux/Windows builds (they read the version
off a `v<version>` branch otherwise). The F-Droid build takes its version from
`android/app/local.properties` instead (see below).

> Staging **overwrites** the release copies under `BUILD_HOME` with your local
> source. Re-run `run.sh`'s version staging before a real release.

## Prerequisites

- **All:** Docker Desktop running (Linux + F-Droid), Go + gomobile on `PATH`
  (`/usr/local/go/bin`, `~/go/bin`).
- **Linux:** `zig` (`brew install zig`); one-time cgo cross toolchain via
  `(cd sdk/cgo && make init)`.
- **Windows:** QEMU (`brew install qemu`) and the Windows ARM VM image at
  `build/all/windows/output/windows-arm64.qcow2` — built once with
  `build/all/windows/setup.sh` (see `build/all/windows/README.md`).
  On x86-64 Linux: docker and `/dev/kvm` instead, see "Windows on a Linux host".
- **Android (F-Droid):** a signing config at `$WARP_HOME/release`, and the
  `android` repo already configured for the ungoogle flavor (its
  `v<version>-ungoogle` gradle settings + `app/local.properties` with
  `warp.version`/`warp.version_code`). See the `build-fdroid.sh` FIXME re: Apple
  M4 + Docker.

## Linux — deb + install tarball + rpm + Arch package + AppImage

Cross-builds the cgo SDK `.so`s natively (zig), then builds the daemon `.deb`,
the daemon `install.sh` tarball, the daemon `.rpm` and Arch `.pkg.tar.zst`, and
the GUI AppImage in Ubuntu Docker containers (22.04 for the daemon, 24.04 for
the GUI; arm64 native, amd64 under qemu emulation) — meson build + the linux
repo's packaging scripts; artifact names are normative in `linux/MIGRATION.md`.

```bash
SRC_HOME=/Users/you/urnetwork \
EXTERNAL_WARP_VERSION=0.0.0-0 \
ARCHES=arm64 \
OUT_DIR=/tmp/linux-out \
  build/all/build-linux.sh
```

- `ARCHES` (default `"amd64 arm64"`) — set `arm64` for a faster native-only
  build; the cgo SDK still cross-builds both arches (only the packaging step is
  limited).
- Output: `urnetwork-daemon_<v>_<arch>.deb`,
  `urnetwork-daemon-<v>-<arch>.install.tar.gz`,
  `urnetwork-daemon-<v>.<rpmarch>.rpm`,
  `urnetwork-daemon-<v>-<pkgarch>.pkg.tar.zst` (`<rpmarch>` and `<pkgarch>` are
  `x86_64`/`aarch64`), and `URnetwork-<v>-<arch>.AppImage` in `OUT_DIR`
  (default `$BUILD_HOME/out/desktop/linux`). The AppImage has no `.zsync`.

## OpenWrt — apk + ipk

The openwrt repository builds its own release: a static Go binary
(`CGO_ENABLED=0`) for each CPU family OpenWrt runs on (arm64, arm, amd64, 386
and the four MIPS families, softfloat), packed as an `.apk` (OpenWrt 25.12 and
the snapshots; `apk mkpkg` in a pinned Alpine container) and an `.ipk` (OpenWrt
24.10) for each OpenWrt package architecture, plus the tarball its feed
Makefile downloads. It checks every file, and runs the arm64 binary on
OpenWrt's userland, before it returns. It builds the sibling checkouts its
`go.mod` replaces (sdk, connect, glog, quic-go, goidenticons, gvisor):

```bash
cd openwrt
VERSION=2026.1.1-1000000000 OUT_DIR=/tmp/openwrt-out scripts/build-release.sh arm64
```

- Name GOARCHes to limit the families (default: all eight); `run.sh` builds
  all of them into `openwrt/build/release` and uploads every package.
- `openwrt/test.sh`, which the release's test loop runs, builds and checks the
  arm64 release; `openwrt/tests/openwrt-rootfs.sh` installs, upgrades and
  removes the packages on OpenWrt 24.10, 25.12 and a snapshot (needs network).

## Windows — MSI

Everything builds inside the local QEMU/HVF ARM Windows VM: it boots headless,
the build home is rsync'd in, the cgo SDK DLLs build (Go + llvm-mingw), then the
app MSIs (x64 + arm64).

```bash
SRC_HOME=/Users/you/urnetwork \
EXTERNAL_WARP_VERSION=0.0.0-0 \
OUT_DIR=/tmp/windows-out \
  build/all/build-windows.sh
```

- Output: `.msi` files in `OUT_DIR` (default `$BUILD_HOME/out/desktop/windows`).
- This is the heaviest build (VM boot + in-VM Go/MSVC compile). Watch the VM at
  `vnc://127.0.0.1:5901` (password `windows`).

### Windows on a Linux host

An x86-64 Linux machine with KVM and docker builds the MSI too, in an x64 Windows 11 guest. Nothing is installed on the host: QEMU runs in a
container that is given `/dev/kvm`. Make the VM once as `all/windows/README.md` "Windows on a Linux host" says, then:

```bash
export WINDOWS_VM_HOST=linux-kvm            # and the IMAGE, SSH_KEY and ports the VM was made with
SRC_HOME=/home/you/urnetwork \
EXTERNAL_WARP_VERSION=0.0.0-0 \
WINDOWS_BUILD_ARCHITECTURES=amd64 WINDOWS_BUILD_SKIP_CONTRACT_TESTS=1 \
OUT_DIR=/tmp/windows-out \
  build/all/build-windows.sh
```

Built so on 2026-12-23: an unsigned x64 MSI in 100 minutes, on a busy 12-core machine with the image on a USB disk. The guest has 6 processors
and 14 GB; the app's compilers take 2 GB each, so less memory makes it swap. `arm64` has not been built this way yet.

## Android — F-Droid (github/ungoogle APK)

Builds the github/ungoogle APKs in the F-Droid buildserver container (gradle
`buildSdk assembleGithub`), the context F-Droid's reproducible-build check needs.

```bash
WARP_HOME=/Users/you/urnetwork \
SRC_HOME=/Users/you/urnetwork \
  build/all/build-fdroid.sh
```

- `WARP_HOME` is required (the release signing config at `$WARP_HOME/release` is
  mounted into the container).
- The version comes from `android/app/local.properties` (not
  `EXTERNAL_WARP_VERSION`); the staged `android` working tree must carry the
  ungoogle gradle settings + `local.properties` (staging copies it AS-IS).
- Output: APKs in `$BUILD_HOME/android/app/app/build/outputs/apk/github/release/`.

## iOS and macOS on a Linux host — xtool (compile check)

[xtool](https://github.com/xtool-org/xtool) is an open source replacement for
Xcode's build. Version 2 (beta) reads our `app.xcodeproj` as it is, synchronized
folders and system extensions included. On 2026-12-22, 2.0.0-beta.5 with Xcode
27.1 compiled and linked the `URnetwork` scheme for iOS and for macOS, and
`URnetworkDirect` for macOS, with 0 errors. The result is a **check of the code,
not an app to run**: it is built from a changed copy, unsigned, and on an sdk
without code. Released apps are built, signed and uploaded on a Mac by `run.sh`;
this never replaces that.

> ### Read the licence before you download Xcode.
>
> The SDKs exist only inside Xcode, and the
> [Xcode and Apple SDKs Agreement](https://www.apple.com/legal/sla/docs/xcode.pdf)
> sets the terms. It lets you install on **Apple-branded computers** that you own
> or control, and prohibits running any part of it on other hardware. Its opening
> note also says use is "authorized only for execution on an Apple-branded product
> **running macOS**". So a PC is out, and a Mac that runs Linux meets the hardware
> terms but not that note. Whoever holds the Apple account decides. Keep the files
> on that machine: out of git, images and shared storage.

### What you need

- **Swift 6.4 for Linux** from [swift.org](https://www.swift.org/install/linux/)
  (3.5 GB; run with 6.4.1), its `usr/bin` first in `PATH`.
- **xtool 2.0.0-beta.5.** Version 1 builds SwiftPM packages only.
- **`rsvg-convert`** (`librsvg2-bin`) for the SVG images, and Go for the sdk.
- **`Xcode_27.1.xip`** (27A9275), the version xtool's guide names: 2.0 GB, sha1
  `d8b1d16397e6f2faab34bd48b19692a3f7797b9d`. Get it signed in, from
  <https://developer.apple.com/download/all/?q=Xcode>. Our releases are built with
  27.3 (27C47), so the Mac build has the last word.
- An x86-64 host; xtool also ships for arm64, not tried here. AVX2 is not needed:
  all of this ran on a Xeon E5-2697 v2.

### Setup

```bash
mkdir -p ~/xtool && cd ~/xtool
curl -fLO https://github.com/xtool-org/xtool/releases/download/2.0.0-beta.5/xtool-x86_64.AppImage
echo "40f3e09574912254486c3f27456618409e7cb305b1997e59ddbe09b4f42f14b9  xtool-x86_64.AppImage" | sha256sum -c
chmod +x xtool-x86_64.AppImage && ./xtool-x86_64.AppImage --appimage-extract
export XTOOL=~/xtool/squashfs-root/usr/bin/xtool
export CFFIXED_USER_HOME=~/xtool/home   # else it writes ~/.config/xtool and ~/.swiftpm; HOME alone is ignored
"$XTOOL" xcode install --slim ~/Downloads/Xcode_27.1.xip
"$XTOOL" xcode status
```

The install takes half a minute and 1.8 GB, and keeps the iPhoneOS 27.1,
iPhoneSimulator 27.1 and MacOSX 27.0 SDKs. No Apple account, so no `xtool auth`.

### The sdk framework

The app links `sdk/build/apple/URnetworkSdk.xcframework`, and its VPN extensions
`URnetworkExtensionSdk.xcframework`. `make build_apple` makes both and needs a Mac.
A compile check needs only their headers, which gobind writes on Linux from the
sdk as it is, uncommitted changes included. `stub-apple-sdk.py` puts them over a
binary in which every function stops the program. From the workspace folder, about
3 minutes:

```bash
xcode=$CFFIXED_USER_HOME/.config/xtool/components/xcode/Xcode.app/Contents/Developer
fw=/tmp/xtool-sdk; mkdir -p $fw
(cd sdk/build && go build -o $fw/gobind golang.org/x/mobile/cmd/gobind
 export GOOS=ios GOARCH=arm64 CGO_ENABLED=0
 $fw/gobind -lang=objc -outdir=$fw/app -tags=ios,sdk_mobile_bind github.com/urnetwork/sdk
 $fw/gobind -lang=objc -outdir=$fw/ext -tags=ios,sdk_mobile_bind,ios_extension github.com/urnetwork/sdk github.com/urnetwork/sdk/hotspot)
DEVELOPER_DIR=$xcode build/all/stub-apple-sdk.py $fw/app/src/gobind URnetworkSdk $fw
DEVELOPER_DIR=$xcode build/all/stub-apple-sdk.py $fw/ext/src/gobind URnetworkExtensionSdk $fw
```

The apps also link ONNX Runtime, for the check behind Automatic approvals, from
`apple/app/URnetworkSafetyCheck`. On a Mac its `build.sh` makes the library from
source and has to run before Xcode opens the project (`all/run.sh` and
`apple/build.sh` do it). It needs cmake and python3 and keeps what it made.

Released frameworks do not do: `URnetworkSdk-<version>.xcframework.zip` has the API
of that release only, and the extension framework is not published.

### Build

The app has parts xtool cannot take, so build from a copy. `stage-xtool.py`
makes the copy, changes only that, and prints each change. `DEVELOPER_DIR` must not
be set here: xtool then ends with "Could not initialize build system".

```bash
export XDG_CACHE_HOME=$CFFIXED_USER_HOME/.cache   # else the Swift packages go to ~/.cache/org.swift.swiftpm
build/all/stage-xtool.py apple /tmp/xtool-ios ios $fw
(cd /tmp/xtool-ios/apple/app && "$XTOOL" dev build --scheme URnetwork --triple arm64-apple-ios)

build/all/stage-xtool.py apple /tmp/xtool-macos macos $fw
(cd /tmp/xtool-macos/apple/app && "$XTOOL" dev build --scheme URnetwork --triple arm64-apple-macosx)
(cd /tmp/xtool-macos/apple/app && "$XTOOL" dev build --scheme URnetworkDirect --triple arm64-apple-macosx)
```

From nothing, on a busy 12-core Mac Pro of 2013, iOS took 10 to 15 minutes and
macOS 10 to 17, with 2 to 3 more for the direct download app. A copy with its
build is 1.5 to 2 GB. Stage again after an edit and only what changed is compiled,
about 2 minutes. xtool stops at the first target that fails, so targets after it
are not checked; when it fails without a message, run it again with `-v`.

### What it cannot do

| Part of our app | With xtool on Linux |
|---|---|
| Asset catalogs | iOS only, without HEIC: the copy has grey placeholders for the login carousel. None for macOS; the names of the assets are checked |
| `LaunchScreen.storyboard` | no `ibtool`; left out of the copy |
| `ProPixellate.metal` | needs Apple's Metal tools; left out |
| Plural strings with two numbers | refused, though Apple's tool takes them; the copy keeps one form |
| App Intents | no metadata, so Shortcuts are missing |
| `URnetworkVPN`, `URnetworkWidgets` | name no `SDKROOT`, which means Linux here; the copy sets it |
| Signing | off in the copy, as in `build.sh`; xtool has none for Mac apps |
| Tests, simulator | need a Mac |

For an app that runs, use `apple/build.sh` (unsigned) or `run.sh` on a Mac.

## Common env vars

| Var | Applies to | Meaning |
|---|---|---|
| `SRC_HOME` | all | local monorepo root; stages each needed repo from `$SRC_HOME/<repo>` |
| `SRC_<REPO>` | all | per-repo local source override (e.g. `SRC_SDK`), beats `SRC_HOME` |
| `EXTERNAL_WARP_VERSION` | linux, windows | release version stamp (e.g. `0.0.0-0`); required when staging local |
| `BUILD_HOME` | all | build root (default: `build/`); staging destination |
| `OUT_DIR` | linux, windows | where artifacts land (existing ones are cleared) |
| `ARCHES` | linux | packaging arches (default `"amd64 arm64"`) |
| `WARP_HOME` | fdroid | release signing config root |

## Caveats

- Staging overwrites `BUILD_HOME/{sdk,connect,glog,quic-go,<app>}`; re-stage via `run.sh`
  before a release.
- These are full app builds (deb+AppImage/MSI/APK), not just compiles — they take
  minutes (Windows the longest). A failure at the app-compile step means your
  code doesn't compile against the SDK; a failure later (packaging/linter) does
  not.
- No `SRC_*` set ⇒ the script builds whatever is already staged in `BUILD_HOME`
  (the normal release path); nothing changes.
