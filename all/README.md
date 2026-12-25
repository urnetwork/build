# build/all — release pipeline (`run.sh`)

`run.sh` runs on the macOS (Apple Silicon) build host. Most prerequisites are
checked by the script at startup; the two below are host setup it can't do for
you. See `build/DESKTOP_BUILD.md` for architecture and `windows/README.md` +
`linux/README.md` for the desktop builds.

## Exact-version recovery

Use `xops/builder/build.sh --resume <exact-external-version>` only after the
failed invocation reports `release checkpoint sealed`, exits, and finishes
owned cleanup. Normal invocation still starts a full new release. Preparation
(source refresh, candidate checks, versioning/module transforms and initial npm
publication) is deliberately not replayable mid-flight. After its seal, actual
SDK/CLI/app/IP-database/service-image stages retain independent, hash-checked
artifacts, timings and success evidence under the private
`$WARP_HOME/.release-checkpoints/<version>/` tree. This can consume tens of GiB;
there is no automatic deletion of recoverable releases.

Resume preserves the version and verifies the source/index/untracked-input
graph (including standalone MMM and generated SDK module sums), relevant
options/publisher plan, host tool identities/effective Go configuration,
candidate-gate outputs and exact
remote release tags. It does not pull/reset/allocate a new version. Completed
builds restore their declared output paths from verified copies; interrupted
local stages retry. Publication reads reconcile exact GitHub draft IDs, asset
digests, npm tarballs and immutable image manifests. All remaining gates,
migrations and rollout waves still execute. Code changes, missing/corrupt
cache, remote conflicts, unjournaled source mutations and ambiguous image,
Apple or multi-registry uploads fail closed; never edit JSON to mark success.
An interrupted image build/import retains publication intent: even if its tag
is currently absent, a daemon-owned BuildKit job may still push it later.
Resume never starts a second push for that intent. Only observed command
success, a matching registry receipt and a completed checkpoint permit reuse;
lock recovery does not establish BuildKit job termination or clear intent.
If the operator explicitly identifies separate Codex CLI and tool-host processes
as their current controllers, recovery may use
`python3 -B all/release-state.py recover-lock "$WARP_HOME" --control-session-pid <cli-pid> --control-session-pid <host-pid>`.
The option is repeatable; attest each PID explicitly and verify it immediately
before recovery. Never infer additional hosts from an idle Codex process. Each
PID must be live and owned by the current user: either `codex`, or
`codex-code-mode-host` with a same-user `codex` ancestor.
Only the specified processes and their same-user ancestors are exempt from workspace-CWD
inventory. Descendants, other workspace processes, recorded release groups,
QEMU VMs, writable container binds, and the kernel lock still block recovery.
The flag is accepted only by `recover-lock` and grants no resume eligibility.
The host-tool seal does not make existing container/VM package installations
fully hermetic (for example F-Droid's buildserver tag/apt inputs). Eligible
retried non-publishing container stages still execute their original gates.

IP database publication keeps the sealed config checkout on its exact generated
commit. If config `main` advances, one bounded retry combines only disjoint
remote changes using a temporary Git index and publishes a merge commit; it
does not rebase or check out those changes locally. Competing changes to the
generated version paths fail closed. An interruption before the IP source
transition and output checkpoint finish still requires a fresh full release.

Private Go module prefixes and Git SSH rewrites are configured process-locally
before both fresh preparation and the first resume validation. Reapplying this
setup preserves caller settings and does not append duplicate canonical rules.
Effective Go input drift still fails validation; setup never changes a seal.

Exact GitHub reconciliation GETs wait on positively identified primary or
secondary rate limits, honoring reset/Retry-After with at most four attempts
and a 3700-second total retry budget per request. No extra metadata calls or
weaker asset checks are used. Authentication failures, ordinary 403s, invalid
JSON and transport failures stop immediately. This read-only retry does not
replay draft POSTs or finalization PATCHes, change the account's API allowance,
or replace the separate upload helper's explicit-rejection policy.

Before generators, candidate builds or version allocation, component Node
readiness reads exact `NODE_VERSION` pins from tracked Makefiles and version
files (`.nvmrc`, `.node-version`) in the selected build submodules and standalone
MMM checkout. It executes `node --version` through nvm for each distinct pin;
an installed directory alone is insufficient. Missing versions fail with their
owning recipes and exact `nvm install` commands; the check never installs tools
or substitutes the host's default Node. Resume repeats this check after source
validation. The primary Node/npm startup version checks remain required.

The selected server's runtime-package helper also warms every locked service
payload before candidate work. It retries transient HTTP failures within fixed
bounds and verifies exact sizes/hashes. Each image stages those verified cache
bytes again before BuildKit, whose offline install independently checks the
literal payload hashes. A provider outage fails early or uses already verified
bytes; it never triggers an automatic retry of an uncertain image publication.

After shared localization generation and before candidate builds or version
allocation, the harness renders every onboarding email template in every
supported locale without calling Brevo. Both this check and the later Brevo
export explicitly use the selected `build/localizations` checkout, so missing
keys or translations fail before artifact publication and Main mutations.
When configured, reengagement gets the same early check and selected store.
The early gate also queries both pinned generators' read-only `state-path`
interface without requiring an upload receipt to exist yet. After each program
writes and commits its config, an immediate, separate checkpoint transition
requires a well-formed positive template-ID map at that reported path and the
exact output of the pinned `mergeTemplates` function for that program's root.
Missing state, unrelated config changes and combined unobserved commits fail
closed; a `dist/` copy is never fabricated to satisfy the checkpoint.

Before generators, candidate builds or version allocation, Windows readiness
checks the existing base image, its smoke-tested provisioning receipt, matching
Go pin, existing SSH key and QEMU firmware. This is an offline check: it never boots or
reprovisions a VM or creates a replacement key. Missing/stale receipts require
explicit operator provisioning. The later Windows build still verifies the
actual guest's servicing policy, Go and CMake. Resume repeats readiness only
when Windows has not already completed with verified retained artifacts.

`govulncheck` must be installed on the host. After bootstrap Warpctl compilation,
both existing Linux binaries undergo strict binary scans within a shared
300-second deadline, before candidate checks and publication. This catches
reachable compiler/standard-library and bootstrap dependency vulnerabilities
early without another platform build. It supplements the OSV dependency check;
every final service binary still passes its own mandatory scan before its
image can publish. It does not attest code absent from the bootstrap binaries.

Failure guidance reads the verified private journal without provider probes.
Unresolved image, Apple or SDK publication intent prints reconciliation
instructions instead of a resume command; a stopped process or absent tag
still cannot clear intent. Corrupt journals never yield resume guidance.

Before candidate sites, on resume and immediately before production mutations,
read-only preflight checks Main LAN database identity/head/capacity and
Grafana/Brevo authorization, then invokes Warp's exact deployment guard planner
with `--preflight`. The early check permits missing future images only; real
deployments still require them. SQL uses enforced read-only SELECT paths,
never the potentially mutating `db version` helper. Production probes have a
300-second overall deadline (the native helper compile is separately bounded
to 300 seconds). The native database/Grafana/Brevo gate runs first, then at
most two services are checked concurrently. Each service retains Warp's exact
guards, 20 sequential fresh-connection samples per observed block and clean-pass
retry rules; all 12 services must pass. A failure or deadline cancels and reaps
the owned probe groups, including registry/status child processes. Probes do
not announce, promote, initialize selectors, or send messages. Health is
checked again later, not assumed to persist.

Kernel locking covers the process group, including FD-closing descendants via
a separate reaper. Detached VMs/daemon containers require cleanup inventory:
an uncertain exit blocks a new writer until
`python3 build/all/release-state.py recover-lock "$WARP_HOME"` verifies no
recorded group/workspace-CWD/QEMU/writable-Docker-bind writer. Never remove the
lock file or kill unrelated work. The fuller commands, limitations and
Sol/medium triage versus Astra/max repair policy are in
`xops/builder/BUILD.md`. Private state/log modes do not propagate umask 077 into
Apple artifact builds; children use 022 and retained signing modes are checked.

Focused hermetic verification (no provider writes):

```sh
cd build
GO111MODULE=auto GOMAXPROCS=2 go test -p 1 ./all
cd all
python3 -B -m unittest -v test_release_recovery.py test_release_sources.py test_release_entrypoint.py test_release_preflight.py test_grafana_curl_auth.py
```

The release disclosure scan (`release_disclosure_scan` in `run.sh`) holds every
string the shared localization store generates, the production compute
policy's release copy where the release carries one, and what ur prints, to
the operator's registry of staging-only identifiers
(`UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE`) through server's `sidecarctl compute
policy scan-corpus`. What ur prints is read from what it is built from rather
than from a running ur, whose listings need a daemon and a signed policy: for
each target in `sidecar/cli/Makefile` (`TARGETS`, and `ENGINE_TARGETS` with the
`ur_engine` tag), `go list -deps` names the packages the release compiles, in
the Makefile's build environment, and every string literal of their Go files
under `sidecar/` and every file they embed is scanned. That covers ur's help,
usage lines, listing labels and errors; comments, tests, files only the staging
build compiles, and packages of other modules (the sibling checkouts `connect`,
`glog`, `quic-go` and `gvisor` among them) are not scanned. A Makefile whose go
builds differ from the ones the scan lists (another environment, another tag)
stops the release until the scanner follows it. The scan cannot pass an
identifier that production code itself carries, so the registry lists only what
a production build must never hold: production ur names the staging policy's
namespace (`ur-compute-policy-staging`) and file (`compute-policy-staging.json`)
to tell staging policies apart, and a registry that lists either stops every
release. Its tests that start no process run anywhere; the ones that do run
only under the supervisor, which holds every process they start and prints its
census (`--go` runs the fixture that lists a synthetic ur with a real go):

```sh
cd build/all
python3 -B -m unittest test_release_disclosure_corpus test_release_disclosure_supervisor
(cd "$BUILD_HOME/server/sidecarctl" && CGO_ENABLED=0 go build -o "$TMPDIR/sidecarctl" .)
python3 -I -B release-disclosure-supervisor.py fixtures --matcher="$TMPDIR/sidecarctl" --go="$(command -v go)"
```

The canonical-entrypoint fixture runs unchanged copies of both production
scripts against real disposable Git/state/cache boundaries and fake host/
provider commands, with genuine read-only `go env` probes: a failed mobile SDK
stage retries while the passed SDK and all three completed CLI stages are
reused. Changed effective Go inputs, adjacent source changes and corrupt
retained outputs still refuse reuse. It does not claim an end-to-end real
release or deployment.

Each release builds the browser candidate once and publishes its `index.html`,
`loader.js`, `worker.js`, `sidecar.wasm`, `sidecar-store.wasm` and
`sidecar-proof.wasm` alongside the native ur artifacts. `SHA256SUMS` covers all six. factury/release's `ur-github` channel signs a
nightly's ur files and publishes them as the newest release of
urnetwork/sidecar, where `ur update` and install.sh read them. The MMM image
serves the six files of that newest signed release, so of one before this
build's: `make fetch-promoted-sidecar` builds ur from this release's sidecar and
runs `ur release fetch`, the check `ur update` does, into
`.release-checkpoints/ur-site/release`, and the image runs `ur release verify`
on it again before it copies a file. ur.io's signed-out page reads the same
release's statement at `/app/ur/latest.json`. While urnetwork/sidecar has no
release of ur, the image has neither copy.

Two scripts read a published release, as `ur release fetch` writes it, and both
ask `ur release verify` first (`ur-verified-release.zsh`): `ur-channels.zsh`
renders the Homebrew and winget files, and `ur-cloud-publish.zsh` makes a
release's cloud images public (`cloud/README.md`). Nothing in this repository
signs a release of ur.

A run that stops with "these files of sidecar are not as commit ... has them"
found a changed sidecar checkout: ur-release.json names the commit ur was built
from, so that anyone can build it again, and ur is built from nothing else.

The final MMM image build sets `UR_PRESERVE_NETWORK_STATS=1` only for that
command. Candidate checks still refresh and verify the network snapshot before
it is committed and sealed; the final rebuild consumes those same bytes. The
cross-repository regression executes the canonical command through a real
Warpctl, the real nested Makefiles and the real statistics generator, with
synthetic feed/compiler/package/image boundaries and no provider writes. Run
from the build repository root:

```sh
python3 -B all/mmm_release_inputs_test.py --warpctl /path/to/warpctl --mmm /path/to/mmm -v
```

This fixture requires those inputs explicitly (no skipped coverage) and checks
candidate refresh, frozen final inputs, and failure gates before publication.

## Required release components

Every enabled component and attempted release-input generator in `run.sh` is a
release gate. iOS/macOS build, signing/export, validation, store upload, and GitHub
upload failures stop the release; missing, empty, or stale Apple exports cannot
stand in for a new build. Windows/Linux must produce all outputs for their existing
selected architecture/role plans, including RPM, Arch packages, and the existing
single-architecture Flatpak. Every GitHub artifact must be a nonempty regular file.

Notifications and best-effort VirusTotal observations are not build components.
`BUILD_TEST`, `CONNECT_IP_UPDATE`, and `WARP_SKIP_DEPLOY` keep their explicit
opt-in/skip behavior; commented-out build targets remain disabled.

The GitBook `docs` repository is retired and is no longer a release submodule.
The current documentation and legal sources live in `$WARP_HOME/mmm/ur.io/docs`.
The mmm service's build (`$WARP_HOME/mmm/mmm`, the nginx front for the sites
whose source lives in mmm) reads that corpus for ur.io; documentation
generation and the web and mmm checks remain required. Historical release tags
retain their original `docs` submodule pins.

The mmm service builds beside the web build from the checked and sealed
`$WARP_HOME/mmm` checkout. Generated site outputs normally land on `main`. If
remote `main` advances during preparation, the release seals the checked source
and generated outputs on a local `v<version>` branch. The next full build pulls
`main`, and a same-version resume verifies the sealed checkout. The Go module's
warp replacement is pinned to this release's `warp` submodule through a temporary
workspace. Rollout deploys mmm first in every wave before load balancers route
its hostnames. Proxy closes every wave, so a quarter of its blocks restarts per
25/50/75/100% wave instead of all at once; gossip deploys once at 100%.

Every rollout promotion except config-updater's (which restarts nothing) first
waits for the SN25 validator to be idle (`deploy-rollout.zsh`): its newest
intent, read from its health gauges through Grafana with the vault's Grafana
admin credential, must be the current native epoch's and read finalized or
applied, with at least 15 minutes to the next native-epoch boundary (every 360
blocks, the head read from the public Finney RPC). Unusable gauges are read
again for 10 minutes, then the gate falls back to boundary timing alone (no
deploy in the first 45 minutes after a boundary or the last 15 before one).
After 80 minutes of waiting it gives up with a warning and does not wait again
until the validator reads idle. `grafana-curl-auth.py` hands the credential to
curl on stdin. The operator guide (`xops/builder/BUILD.md`) has the details.

The extension consumes the exact localizations version published by the same
release. It has no npm SDK dependency: it builds against this run's `sdk/js`
checkout. Before editing its lockfile, `run.sh` uses a new empty npm cache on
every readiness attempt to fetch and inspect the exact package tarball. This
prevents an early cached ETARGET/E404 response from hiding a version after it
reaches the registry. Expected ETARGET/exact-tarball
E404 propagation misses retry for at most 60 attempts at 10-second intervals;
authentication, transport, and other registry failures remain immediately
fatal. The bounds can be changed for controlled testing via
`NPM_PACKAGE_READY_MAX_ATTEMPTS` and
`NPM_PACKAGE_READY_RETRY_DELAY_SECONDS`. The subsequent dependency install also
uses a new empty cache on every attempt, because npm's normal cache or another
registry edge can still replay an earlier ETARGET after the independent
readiness probe succeeds. Only an ETARGET naming that exact release dependency
is retried, for at most 6 attempts at 10-second intervals; all other install
failures are immediately fatal. Its controlled-test bounds are
`NPM_INSTALL_READY_MAX_ATTEMPTS` and
`NPM_INSTALL_READY_RETRY_DELAY_SECONDS`. npm acknowledges a publish with HTTP
202 before asynchronous processing finishes, so the localizations publisher
also owns this readiness proof. If an accepted job is still absent after the
full window, it resubmits the same immutable version once and proves readiness
again. Hard failures are not resubmitted; `NPM_PUBLISH_READY_MAX_ATTEMPTS`
changes the accepted-publication bound only for controlled testing.

## Passwordless sudo (required when tests are enabled)

When `BUILD_TEST` is set, `run.sh` brings up a local test environment
(`server/local/run-local.sh`) around the test phase. That script uses `sudo` to
add a loopback alias and edit `/etc/hosts` — in an unattended build a password
prompt would hang, so the build user needs passwordless sudo:

```bash
sudo visudo -f /etc/sudoers.d/urnetwork-build
# add one line (replace <user> with the output of `whoami`):
#   <user> ALL=(ALL) NOPASSWD: ALL
```

`visudo` syntax-checks and writes the file `0440` root-owned (never edit
`/etc/sudoers` directly — a syntax error there locks you out of sudo). macOS's
`/etc/sudoers` already ends with `@includedir /private/etc/sudoers.d`, so it takes
effect immediately. Verify in a new shell: `sudo -n true && echo ok`.

> This gives that user root with no prompt — fine for a dedicated build machine,
> not a personal daily-driver. Not needed if you never set `BUILD_TEST`.

## Homebrew packages

The desktop app bundles build locally via virtualization:

```bash
brew install qemu            # Windows MSI build — local ARM Windows VM (HVF)
brew install gnu-sed         # run.sh uses BUILD_SED=gsed (GNU sed)
```

- **qemu** — the Windows build (`build/all/windows`) boots a local ARM Windows VM
  (driven directly, not Packer). Run `windows/setup.sh` once to install + smoke-test
  the image (needs a Win11 ARM64 ISO + `virtio-win.iso`).
- **Docker** (Docker Desktop) — the Linux deb/tarball/AppImage artifacts build
  in a container (`build/all/linux`), and the local test env above also needs it.
  Usually already installed; otherwise `brew install --cask docker`. Run
  `linux/setup.sh` once to build + smoke-test the Linux builder container.

The language toolchains (`go 1.27.5`, `java 21`, `node`/`npm`, the Android SDK,
`warpctl`) are validated by `run.sh` at startup — install those per the main build
docs.

## Desktop-build env vars

Full list in the header of `run.sh`. Desktop-specific:

- `WINDOWS_ISO` / `VIRTIO_ISO` — only for the **first** Windows image build
  (reused after; `windows/setup.sh` can also build it out of band).

## Rebuilding just one platform's artifacts

`build-windows.sh`, `build-linux.sh`, and `build-fdroid.sh` are the extracted
build parts of `run.sh`. They use the local branches AS-IS — no pulls, no
checkouts, no version staging — so after a release run has configured the
version branches, re-run one standalone, e.g. when a VM or container build
flaked. Uploading to the GitHub release stays in `run.sh`.

- `build-windows.sh` / `build-linux.sh` — the cgo SDK zip + the app bundles
  (MSIs / debs+install-tarballs+AppImages). The version comes off the `windows`/`linux` repo's
  `v<version>` branch (or `EXTERNAL_WARP_VERSION` / `WARP_VERSION` from the
  env); artifacts land in `${BUILD_OUT:-<build home>/out}/desktop/` (override
  with `OUT_DIR`).
- `build-fdroid.sh` — the android github/ungoogle flavor APKs, built in the
  F-Droid buildserver container. Needs `WARP_HOME` and the android repo on its
  `v<version>-ungoogle` branch; APKs land in the android gradle outputs dir.
  Its fixed 12 GiB memory cap fits the host's Docker minimum of 16 GiB. The
  previous 8 GiB cap could stall SDK compilation in reclaim with OOM kills
  disabled even when the Docker VM had spare memory.
  The container sees the build tree at `/home/vagrant/build/com.bringyour.network`,
  the path F-Droid builds this app at: gomobile's absolute replace paths reach the
  module info of `libgojni.so`, so F-Droid's rebuild can only match the published
  APK if both ran at the same path.
  The script is both the host launcher and the container entrypoint (its
  `container-build` phase), and the fdroiddata recipe seds the pinned go
  version out of it — keep the recipe's prebuild path in sync if it moves.
  run.sh pushes `v<version>-fdroid` (on the `v<version>-ungoogle` commit) only
  after the github APKs in the `v<version>`, `+2` and `+3` releases are
  published, and only if the `libgojni.so` in both per-ABI APKs records no
  local directory outside F-Droid's build path (`fdroid_build_path_check`); a
  version that fails the check keeps its releases and gets no `-fdroid` tag.
  F-Droid should track `UpdateCheckMode: Tags .+-fdroid$`; the plain
  and `-ungoogle` tags are pushed before the builds and can lack APKs.
