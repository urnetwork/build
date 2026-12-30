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

The same holds for the commits a release makes on other repositories' `main`:
connect's generated tables, the apps' generated strings, and the build
repository's version commit, `<host> build ungoogle` and `<version> restore
android pin`. The checkout stays on the source the run checked, and a push to
one of those mains while the release runs neither stops it nor gets into it. If
such a push changes the same file or the same pin, `main` keeps the push, the
release uses its own, and Slack gets a note.

Private Go module prefixes and Git SSH rewrites are configured process-locally
before both fresh preparation and the first resume validation. Reapplying this
setup preserves caller settings and does not append duplicate canonical rules.
Effective Go input drift still fails validation; setup never changes a seal.

The Go versions of connect and the sdk are settled before they are tagged,
because a published version can't be taken away again. `gomodulecheck` builds and
starts a program with the version in a project outside our repositories, where
go ignores the replace lines of our go.mod. A version that fails the check, or
whose check can't run, gets a `retract` line for itself. The release goes on,
and `go get <module>@latest` keeps the last good version. `go-retracted.txt`
names the broken versions from before this check; each release repeats them and
the lines of the release before it.

Exact GitHub reconciliation GETs wait on positively identified primary or
secondary rate limits, honoring reset/Retry-After with at most four attempts
and a 3700-second total retry budget per request. The log names the limit, what
set the wait, and the key's hourly allowance when GitHub gives less than the
usual 5,000 requests. Authentication failures, ordinary 403s, invalid JSON and
transport failures stop immediately. This read-only retry does not replay draft
POSTs or finalization PATCHes, change the account's API allowance, or replace
the separate upload helper's explicit-rejection policy. GitHub's upload server
doesn't say when the hour ends; the helper asks `GET /rate_limit`, which GitHub
doesn't count, and waits until then within its own budget. Before the draft's
POST and the publishing PATCH, which are never sent twice, the script waits for
the next hour if GitHub's last answer said that no request is left.

GitHub counts each request, so a release's files are listed when a run opens the
release and once more before it goes public, not for each upload. A file counts
only when GitHub's own answer to its upload has its name, size, sha256 and the
state `uploaded`. If the answer can't be read or has no sha256, a new list
decides. The last list must hold every file that counted, unchanged, or the
release stays a draft. A restarted run reads a new list.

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

A release carries the signed list of model and computer providers in every app and
in `ur`: `sidecar/attest_policy_release/compute-policy.json` and its `.sig`.
`run.sh` stops at its start while either is missing, empty or not committed, and
again, before a version is allocated, if a device wouldn't take the list. To make
it, sign the list in `factury/release` (`go run . compute-policy run --apply`) and
run the command it prints, which commits the list to sidecar's main.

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
`loader.js`, `worker.js`, `sidecar.wasm`, `sidecar-store.wasm`,
`sidecar-proof.wasm`, `sidecar-tuning.wasm`, `sidecar-cloud.wasm`,
`cloud-return.html` and `cloud-return.js` alongside the native ur
artifacts. `SHA256SUMS` covers all ten, and `sidecar-whole.wasm` where the
key origin's `allowed-origins.json` asks for it (`whole_program`). factury/release's `ur-github` channel signs a
nightly's ur files and publishes them as the newest release of
urnetwork/sidecar, where `ur update` and install.sh read them. The MMM image
serves the ten files of that newest signed release, so of one before this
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

ur.io's browser module is compiled from the checkouts beside mmm (`$WARP_HOME/sdk`
and the ones `sdk/js/go.mod` replaces with a directory), not from the submodules.
A push between the two pulls can leave them at other commits than the submodules:
a full run then checks out the submodule's commit there, before the first build,
and commits the generated connect IP tables in `$WARP_HOME/connect`, both on no
branch. The checkouts stay clean, and the next run returns them to `main`. A
checkout that is missing or has changes of its own stops the release. A resumed
release does not repeat this step.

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

Connect rolls last, one block per wave, and its waves begin only from 07:00Z to
08:15Z or from 20:00Z to 21:30Z, when the database primary has room for a
block's drain. A rollout that comes to connect at another time waits for the
next window with every other service deployed, and the log says every 15 minutes
what it waits for and until when. To begin the waves without waiting, run the
command the log prints, on the builder:

    touch /Users/builder/urnetwork/connect-waves-now

That skips the window only. Each block still waits for the database, the
validator and the epoch freeze, and no wave starts from 23:30Z to 04:50Z, when
the day's data grant and the night's exports use the primary.

A wave also waits while connect on the new release needs clearly more processor
time per client than the blocks not yet on it lead to expect. The log names both
figures. The first such comparison comes after the first full block.

A wave that cannot start within an hour, or once the waves have run 3 hours,
holds the remaining blocks on their old build with a warning. The next release
promotes them. To finish them sooner, run the command the warning prints, on
the builder with no build running:

    zsh -l /Users/builder/urnetwork/build/all/finish-connect-rollout.zsh <version>

It rolls the held blocks one per wave through the same checks. Do not name
several connect blocks in one `warpctl deploy`: that restarts them all at once.

Once connect serves the DNS zone, a release and that command need these settings:

| Setting | Value |
|---|---|
| `DNSEDGE_ROLLOUT` | `1`, or `0` while connect doesn't serve the zone. Without either, a release stops in its first check as soon as services.yml runs a `dnssigner-<host>` |
| `DNS_NS_SIGNERS` | the signers of the hosts that the zone's NS records name, in the order to deploy them |
| `SLO_BURN_CHECK` | the monitor's `check-burn` |
| `DNS_ROLLOUT_CHECK` | the same with a `--status-url` for **every** connect block, the first one to restart above all: a block that is missing there is never read |

The DNS stop rule is then read before each connect block restarts and before the
signer of each NS host: up to three times, a minute apart. If it doesn't read
clean, the release ends there and the command above finishes it. The signers go
last, and only once every connect block is on the release.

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

## sdk server route pin drift

Every nightly posts to Slack when server main has moved past the sdk's server
route pin, and the post fails nothing (owner, 2026-12-21). The sdk's route
tests compare the sdk with the server's route table at the server commit that
`sdk/testdata/server-route-pin.txt` pins, never with a server checkout, so a
server merge alone cannot break the sdk suite and nothing there fails when the
pin falls behind (sdk `AUTHZ-CLIENT.md`, "The server route pin"). The sdk's
`test.sh` prints the same report, but the nightly leaves `BUILD_TEST` empty, so
the suites do not run there.

The step runs right after the pulls, before any step that can stop the
release. At that point the sdk and server checkouts are on the main commits
the release cuts its version branches from. `run.sh` builds
`sdk/tools/serverroutepin` and runs its `check` against the server checkout's
`HEAD`. The tool reads the server with git alone and never fetches. It is
built rather than run with `go run`, which turns every failure into exit 1.
What is posted depends on the tool's exit code:

- 0, in step: nothing. The tool's line is in the build log.
- 1, the server differs: one post with the number of differences (added,
  removed, reclassified) and how many of them the sdk must decide first,
  then the tool's report. The report lists those first, and the post keeps
  its first 20 differences and what to do, in at most 2400 characters (Slack
  takes at most 3000 in a section). The build log has the whole report.
- 2, or any other code, cannot tell: one post that says so, with the first 12
  lines of the tool's output. A tool that does not build is posted the same
  way, with go's output.

The step never stops the release. The IP-database-only run exits before it,
and a resumed release does not run it. To clear the report, move the pin in an
sdk commit, as sdk `AUTHZ-CLIENT.md` says. To see the report by hand, run
`go run ./tools/serverroutepin check origin/main` in the sdk repository, with
the server repository beside it.

## The sdk's generated files and mobile API

Every nightly checks the sdk checkout before it builds anything, whether
`BUILD_TEST` is set or not. Without these checks a declaration that gobind
mishandles stops a release hours later, at the Android library. Files older than
their source stop it at a desktop app that uses a new C function, or cost the
release its Python, Java, C#, Rust and Ruby packages: `make package` refuses
stale bindings, and for the stable packages that is only a warning.

| Check | Repair in the sdk |
|---|---|
| The C interface is what its generator writes (`TestGeneratedArtifactsMatchCurrentSDKSurface`) | `make -C cgo generate`, then `go -C packaging run . generate` |
| The Python, Java, C#, Rust and Ruby bindings are what theirs writes from the C header (`packaging check-generated`) | `go -C packaging run . generate` |
| No constant, number field or interface method of the mobile API has an alias type (`TestMobileApiAvoidsAliasesGobindMishandles`) | declare the basic type, such as `int64` |

All three report before a failure stops the release. Each message names the
files or declarations; the full output is in the build log. A test that reports
no pass, for example because it has a new name, counts as failed. Stale bindings
are a warning: the release goes on without the packages of those five languages,
which can be made later from its libraries. Only a builder that has a key of
their registries stops at its package stage, as with any package that fails.

To run them by hand, from the sdk's root:

```sh
go -C cgo test -count=1 -run '^TestGeneratedArtifactsMatchCurrentSDKSurface$' ./gen
go -C packaging run . check-generated
go -C build test -count=1 -run '^TestMobileApiAvoidsAliasesGobindMishandles$' ./cmd/mobileexports
```

## Cross-platform build guards

Every nightly vets connect, sdk and server for every platform target, whether
`BUILD_TEST` is set or not (owner, 2026-12-21). The step runs after the
dependency scan and before the test phase and version allocation, against the
checkouts the run pulled. A native run type-checks only the host's files, so a
test or file that reaches a symbol another platform lacks (`syscall.Dup2` on
linux/arm64, a macOS-only constant) breaks that platform's suite or build while
every run on the build Mac passes. The repositories' own suites leave the
guards off, since a cold run compiles every package once per target.

Each repository has `TestPlatformTestPackagesCompile` in a package of its own,
`internal/platformtargets`, so it builds on the Mac even when a Linux-only root
test file does not. With `URNETWORK_TEST_PLATFORM_TARGETS=1`, it runs
`go vet -buildtag ./...` with cgo off in every module the repository tracks
(the root and each nested `go.mod` outside `testdata`, less the few a guard
excludes and logs with its reason) for linux/amd64, linux/arm64, darwin/arm64,
darwin/amd64 and android/arm64. sdk also vets its root module with the gomobile
builds' tags: `sdk_mobile_bind` and `sdk_mobile_bind,ios_extension` on
darwin/arm64 (the macOS app and its network extension, which carry the ios
builds' tags), and `sdk_mobile_bind` on android/arm64. The guards cannot vet
ios: vet plans a binary for each test package, which on ios must link with cgo
through Xcode's toolchain. Each guard logs one `platform target <target>: ok`
or `failed` line per target, and the step posts those lines for each
repository.

The same step then checks ios on the build Mac, with Xcode's clang
(`xcrun --sdk iphoneos`): connect's root module, and sdk's root module with
`sdk_mobile_bind` (the app's binding) and `sdk_mobile_bind,ios_extension` (the
packet tunnel extension's), are vetted with their tests, and the root package
the binding wraps is built, with `GOOS=ios GOARCH=arm64 CGO_ENABLED=1` and the flags
gomobile gives the binding (the iphoneos SDK, `-arch arm64`, iOS 16.0 as in
`sdk/build/Makefile`). Each check posts one `platform target ios/arm64 ...`
line. A failed guard or ios check, a guard that reports no target, or no
iphoneos SDK stops the release once every check has reported, naming each
failure. The vet and build output is in the build log.

To run one guard by hand, from the repository's root:

```sh
URNETWORK_TEST_PLATFORM_TARGETS=1 go test -count=1 -timeout 0 -v \
    -run '^TestPlatformTestPackagesCompile$' ./internal/platformtargets
```

`-count=1` is required: go vet reads packages the test binary does not, so a
cached pass can hide a break.

To run one ios check by hand on a Mac with Xcode, from the repository's root
(for sdk, add `-tags sdk_mobile_bind` or `-tags sdk_mobile_bind,ios_extension`
to both go commands):

```sh
export GOOS=ios GOARCH=arm64 CGO_ENABLED=1
export CC="$(xcrun --sdk iphoneos --find clang)"
export CGO_CFLAGS="-isysroot $(xcrun --sdk iphoneos --show-sdk-path)"
export CGO_CFLAGS="$CGO_CFLAGS -miphoneos-version-min=16.0 -arch arm64"
export CGO_LDFLAGS="$CGO_CFLAGS"
go vet ./... && go build .
```

Commands are vetted but not linked for ios: none ships there, and an ios
executable links only through Xcode's external linker.

Fix a break with a build constraint or file name that matches the platforms
the symbol exists on.

## Android binding state gate

Every full nightly run checks that the android app keeps no value in state
that the sdk binding's equals cannot tell from the one before, whether
`BUILD_TEST` is set or not (owner, 2026-12-21). Compose state and Kotlin's
state flows keep the value they hold when the next one is equal, and the
binding's equals is blind to a list and to a type with no exported field, so
such a holder keeps drawing the value before. The check was an sdk test that
read the android checkout beside the sdk. It is now the sdk's
`tools/androidstatescan`, with its allowlist, `binding-state-allowed.txt`, in
the android repository, so an android change fails android's build and the
nightly, never the sdk's suite.

The step runs right after the license list gate, before version allocation
and before the sdk's module fork moves the tool under `sdk/v<N>`. android's
`build.sh` runs the same check beside its license check; `run.sh` builds
android with gradle directly, so it runs the check itself. A holder the
allowlist does not name, or an entry no holder needs any more, stops the
release at `android binding state scan`, each named on a line of its own in
the build log. The tool exits 2 when it cannot read the sdk, the sources or
the allowlist; `go run` reports that as 1, and either stops the release. A
resumed release does not run it.

To run it by hand, from the sdk repository with android beside it:

```sh
go run ./tools/androidstatescan ../android/app/app/src ../android/binding-state-allowed.txt
```

Fix a finding in android: give the holder a policy of its own
(`referentialEqualityPolicy()`) or a value of the app's that compares what it
shows, or, when its blind part never changes alone, list it with that reason.

## Local routes copy gate

Every full nightly run checks that each app's copy of the sdk's local
destinations is the sdk's list, whether `BUILD_TEST` is set or not (owner,
2026-12-21). The sdk keeps one list of the destinations the tunnel never
captures (`tunnel_local_routes.go`), and the apps that cannot ask the sdk for
it keep a copy of it, or of its complement, in the sdk's order: android's
Always-on guard (`VpnLocalRoutes.kt`), which runs before first unlock, where
the sdk cannot load; windows' route table, firewall permits and selftest
capture set (`NetPolicy.h`, `SelfTest.cpp`); linux's route and ruleset tables
(`TunnelPolicy.hpp`); apple's route test fixtures. The check was an sdk test
that read the app checkouts beside the sdk. It is now the sdk's
`tools/localroutescopy`, so an app's change fails that app's build and the
nightly, never the sdk's suite.

The step runs right after the android binding state gate, before version
allocation and before the sdk's module fork moves the tool under `sdk/v<N>`.
Each app's `build.sh` runs the same check for that app; `run.sh` builds the
apps without those scripts (gradle, xcodebuild, `all/build-windows.sh`,
`all/build-linux.sh`), so it runs the check itself, for android, apple,
windows and linux. Every app is checked, then a copy that differs stops the
release at `local routes copy check: <apps>`, each copy named on a line of its
own in the build log with what it holds and what the sdk exports. The tool
exits 2 when it cannot read the sdk's list, the checkout or a copy; `go run`
reports that as 1, and either stops the release. A resumed release does not
run it.

To run it by hand, from the sdk repository with the app beside it:

```sh
go run ./tools/localroutescopy android ../android
```

Fix a difference in the app: change its copy to the sdk's list. When the
sdk's list changes, every app's copy changes with it, and the apps land after
the sdk.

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
  run.sh pushes `v<version>-fdroid-ready` (on the `v<version>-ungoogle` commit)
  only after the github APKs in the `v<version>`, `+2` and `+3` releases are
  published, and only if the `libgojni.so` in both per-ABI APKs records no
  local directory outside F-Droid's build path (`fdroid_build_path_check`); a
  version that fails the check keeps its releases and gets no such tag.
  F-Droid tracks `UpdateCheckMode: Tags .+-fdroid$` and builds every version
  with a tag that ends in `-fdroid`. A nightly has none. The release program
  pushes `v<version>-fdroid` when a version is released, and only where
  `-fdroid-ready` is; the plain and `-ungoogle` tags are pushed before the
  builds and can lack APKs.
