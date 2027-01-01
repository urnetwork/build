#!/usr/bin/env zsh

# Direct and host-wrapper invocations share one lock before any mutations.
RELEASE_SCRIPT="${0:A}"
: "${WARP_HOME:?WARP_HOME must identify the release workspace}"
if ! python3 "${RELEASE_SCRIPT:h}/release-state.py" check-lock "$WARP_HOME"; then
    exec python3 "${RELEASE_SCRIPT:h}/release-state.py" locked "$WARP_HOME" -- "$RELEASE_SCRIPT" "$@"
fi
umask 022

# Expect the following env vars to be set:
# WARP_HOME
# APPLE_API_KEY
# APPLE_API_ISSUER
# GITHUB_API_KEY (release creation, artifact uploads and finalization)
# UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE (the operator's private registry of
#            staging-only identifiers, an absolute path; the release
#            disclosure scan holds every generated app string to it and
#            fails the release without it)
# (optional) BUILD_OUT
# The all-release IP refresh requires geoipupdate and these readable inputs:
# GEOIP_CONF_FILE defaults to $WARP_HOME/vault/mm-geoip.yml (MaxMind YAML)
# ARIN_CREDENTIALS_FILE defaults to $WARP_HOME/vault/arin.yml (replacement key)
# ARIN_RULES_FILE defaults to $WARP_HOME/config/$BUILD_ENV/arindb.yml (reviewed rules)
# ARIN_SUBSCRIBER_CATALOG_FILE defaults to
#            $WARP_HOME/config/$BUILD_ENV/arindb-subscribers/catalog.yml (reviewed
#            subscriber operators). The refresh requires this readable catalog,
#            pins fresh routing, RPKI, registry, cloud, VPN and label evidence,
#            and publishes the augmented database.
# The all-release OFAC crypto-address refresh (refresh_crypto_sanctions) reads
#            OFAC's public SDN list and needs no credentials. A failed download
#            keeps the last committed list, and the release message says so.
# The all-release skill pack (skill-pack.zsh, refresh_skill_pack) reads NVIDIA's
#            public SkillHub and needs no credentials. A failure, or a change it
#            holds for a person, keeps the pack in force, and the release message
#            says so. (optional, one run) SKILL_PACK_ACCEPT=<change id>, as the
#            held message gives it, makes that pack anyway.
# (optional) BUILD_SKILL_PACK_ONLY=1 makes only the skill pack, after the source
#            pulls, and stops.
# (optional) BUILD_IP_DATABASES_ONLY=1 runs only the GeoLite2 and ARIN refresh
#            after the source pulls, under its own version, and stops
#            (ip-databases.zsh; the builder's daily network.ur.ipdb job).
# (optional) ARIN_PREVIOUS_DATABASE_FILE names the arin.mmdb the ARIN canary
#            compares the new build against, instead of the database the
#            $BUILD_ENV config selects now. Set it to the last good database
#            after a bad release (the baseline pin) and clear it once a good
#            release ships (server arindbctl/ARINDB.md, "Dual-database canary").
# (optional) ARIN_CANARY_DECISION_FILE names a copy of the canary decision the
#            $BUILD_ENV score export published ({arindb_canary_decision}).
#            Without the pin, the copy then follows the database the decision
#            protects: a fallback's database is pinned automatically, and a
#            decision that cannot be followed (unreadable, older than six
#            hours, or protecting a database no release directory holds)
#            pauses the ARIN refresh for this release while GeoLite2 still
#            refreshes; the release message says so. Unset, the copy is not
#            gated and the release message says so.
# The supply gate (ip-databases.zsh, arin_supply_gate) holds a new ARIN
#            database, publishing nothing and failing the build, when it adds
#            more than 5% to the risky address space in force or takes more
#            than 5% from the quality-verified space (arindbctl
#            supply-change). (optional, one rerun) ARIN_SUPPLY_GATE_ACCEPT=
#            <build epoch>:<percent>, as the held message suggests, ships it
#            anyway while the database in force is the one built at <build
#            epoch> and the change is at most <percent>; the release message
#            records it.
# (optional) SLACK_WEBHOOK
# (optional) WARP_SKIP_DEPLOY set to skip deployment
# The file .release-hold in WARP_HOME stops the Main migration and every
#            promotion (release-hold.zsh); all/deploy-by-hand.zsh goes on by hand
# (optional) BUILD_URIO_CHANGELOG=0 turns off the changelog generated from
#            local Git: the release body and store notes are then the static
#            changelog (the localizations release note) alone. Unset or 1
#            generates it, below the static changelog
# The ur.io changelog and desktop release metadata are committed inputs.
# Refresh them separately from this build; no GitHub metadata API walk runs here.
# (optional) SDK registry credentials: NPM_TOKEN (or existing npm login),
#            TWINE_PASSWORD/PYPI_TOKEN, NUGET_API_KEY, GEM_HOST_API_KEY,
#            CARGO_REGISTRY_TOKEN, MAVEN_CENTRAL_USERNAME/PASSWORD plus
#            SDK_GPG_KEY_ID, SDK_SWIFT_GIT_TOKEN,
#            CONAN_LOGIN_USERNAME + CONAN_PASSWORD + SDK_CONAN_REMOTE_URL,
#            SDK_VCPKG_GIT_TOKEN. A registry without credentials is skipped.
#            See sdk/PACKAGEMANAGERS.md.
# (optional) NPM_PACKAGE_READY_MAX_ATTEMPTS and
#            NPM_PACKAGE_READY_RETRY_DELAY_SECONDS override the bounded exact
#            package/tarball propagation wait (defaults: 60 attempts, 10s).
# (optional) NPM_INSTALL_READY_MAX_ATTEMPTS and
#            NPM_INSTALL_READY_RETRY_DELAY_SECONDS override the bounded install
#            retry for exact, freshly published dependencies (defaults: 6
#            attempts, 10s).
# (optional) CONNECT_IP_UPDATE set (non-empty) to regenerate the connect IP
#            tables (security, with the Meta prefixes of the WhatsApp
#            exception, + blocker) from their live sources before the tests
#            run, then push them to connect main (commit message stamped with
#            the release version) before the version branches are cut
# (optional) BUILD_APPLE_IDENTITY set (non-empty) to create a per-run apple
#            signing keychain from ~/.identity.p12 + ~/.p12-pw (see the
#            keychain note below and REMOTEBUILD.md option 1)
# The macOS direct-download build (manual Developer ID signing) also needs the
# three Developer ID provisioning profiles in ~/.provisionprofiles/ on the build
# host (see the provisioning profile note at macos_install_provisioning_profiles).
#
# The Windows build image is built once, out of band, by build/all/windows/setup.sh
# (which takes the Windows 11 ARM64 + virtio-win ISOs). run.sh only boots that image
# and rsyncs the build home into it, so it needs no ISO env vars here.
#
# The apple stages need a signing keychain that is unlocked *in this build's own
# login session*: keychain unlock state is scoped to the audit session that ran
# the unlock, so an unlock from any other ssh session is invisible here, CodeSign
# fails with `errSecInternalComponent`, and the required ios/macos build fails
# the release immediately. See REMOTEBUILD.md for
# the full analysis and the ranked options.
# With BUILD_APPLE_IDENTITY set, this script creates a throwaway per-run build
# keychain (REMOTEBUILD.md option 1): it imports ~/.identity.p12 (passphrase in
# ~/.p12-pw, both chmod 600, created by the one-time export in REMOTEBUILD.md),
# grants non-interactive key access to the apple tools, prepends the keychain to
# the user search list, smoke-tests codesign up front, and deletes the keychain +
# restores the search list on exit. The login keychain is never touched.
# Without BUILD_APPLE_IDENTITY (e.g. a GUI dev machine), the login keychain must
# already be unlocked in this session with non-interactive key access granted
# (REMOTEBUILD.md option 2 -- the builder's old ~/urnetwork/build.sh unlock +
# keep-alive pattern). One-time per key in that mode:
#   security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$PW" \
#       ~/Library/Keychains/login.keychain-db
# Verify signing works in the build session (should print no error):
#   echo x > /tmp/t && codesign -f -s "Apple Development: Product Builder (F7RQ5ZZ798)" /tmp/t

# note: if docker fails to build, try 1. removing all images then 2. pruning the build images:
#       docker rmi `docker images -a -q`
#       docker system prune


# Check the complete host toolchain before this script pulls repositories,
# creates a signing keychain, installs an NDK, or performs any other mutation.
# Keep this list in sync with the host-side commands used here and by the
# build scripts this runner invokes. Tools installed by this runner itself
# (currently osv-scanner and warpctl), or inside a purpose-built container
# (including flatpak/flatpak-builder), do not belong in this list.
required_build_tools=(
    bash
    cmake
    codesign
    curl
    docker
    ffprobe
    geoipupdate
    git
    go
    govulncheck
    gsed
    hdiutil
    java
    jq
    lsof
    make
    mktemp
    nc
    node
    npm
    npx
    openssl
    pandoc
    pip
    productbuild
    productsign
    protoc
    python
    python3
    qemu-img
    qemu-system-aarch64
    realpath
    rsync
    scp
    sdkmanager
    security
    shasum
    ssh
    ssh-keygen
    tar
    timeout
    unzip
    xcodebuild
    xcrun
    zip
    zig
)
if [ "$BUILD_TEST" ]; then
    # The acceptance phase and the SDK variant smoke scripts use these host
    # tools. Keep the checks here so a test build fails before the local test
    # environment or any SDK package work starts.
    required_build_tools+=(
        cargo
        clang++
        gem
        gobind
        gomobile
        install_name_tool
        lsof
        mvn
        otool
        pkill
        ruby
        sudo
        swift
    )
fi

# Optional package managers only require their tools when publication is enabled.
# C# uses the shared SDK/version/architecture probe below; dotnet@8 is keg-only
# on Homebrew and does not have to be on the shell's PATH.
if [ "$CARGO_REGISTRY_TOKEN" ]; then required_build_tools+=(cargo); fi
if [ "$GEM_HOST_API_KEY" ]; then required_build_tools+=(ruby gem); fi
if [ "$MAVEN_CENTRAL_USERNAME" ] && [ "$MAVEN_CENTRAL_PASSWORD" ] && [ "$SDK_GPG_KEY_ID" ]; then
    required_build_tools+=(mvn javadoc gpg)
fi
if [ "$SDK_SWIFT_GIT_TOKEN" ]; then required_build_tools+=(swift); fi
if [ "$SDK_VCPKG_GIT_TOKEN" ] || { [ "$CONAN_LOGIN_USERNAME" ] && [ "$CONAN_PASSWORD" ]; }; then
    required_build_tools+=(zig)
fi

missing_build_tools=()
for build_tool in "${required_build_tools[@]}"; do
    if ! command -v "$build_tool" >/dev/null 2>&1; then
        missing_build_tools+=("$build_tool")
    fi
done
if [ -z "$NVM_DIR" ] || [ ! -r "$NVM_DIR/nvm.sh" ]; then
    missing_build_tools+=("nvm (set NVM_DIR to a readable nvm installation)")
fi
if (( ${#missing_build_tools[@]} )); then
    echo "Missing required build tool(s):" >&2
    printf '  - %s\n' "${missing_build_tools[@]}" >&2
    echo "Install every missing tool before running build/all/run.sh." >&2
    exit 1
fi

if [[ "$(go version)" != "go version go1.27.5 "* ]]; then
    echo 'go 1.27.5 required' >&2
    exit 1
fi
if [ "$NUGET_API_KEY" ] || [ "$BUILD_TEST" ]; then
    if ! go -C "$WARP_HOME/sdk/packaging" run . check-tools csharp; then
        echo "NuGet build tools are not ready. Run make -C \"$WARP_HOME/sdk/csharp\" init before starting the release." >&2
        exit 1
    fi
fi
if [[ ! `java -version 2>&1` =~ 'openjdk version "21.0.' ]]; then
    echo 'java 21.0.x required' >&2
    exit 1
fi
if [[ ! `node --version 2>&1` =~ 'v24.14.1' ]]; then
    echo 'node 24.14.1 required' >&2
    exit 1
fi
if [[ ! `npm --version 2>&1` =~ '11.11.0' ]]; then
    echo 'npm 11.11.0 required' >&2
    exit 1
fi
if ! docker info >/dev/null 2>&1; then
    echo 'Docker is required and its daemon must be running.' >&2
    exit 1
fi
if ! xcodebuild -version >/dev/null 2>&1; then
    echo 'A working Xcode command-line toolchain is required.' >&2
    exit 1
fi


builder_message () {
    echo -n "$1\n"
    if [ "$SLACK_WEBHOOK" ]; then
        data="{\"text\":$(echo -n $1 | jq -Rsa .), \"blocks\":[{\"type\":\"section\", \"text\":{\"type\":\"mrkdwn\", \"text\":$(echo -n "$1" | jq -Rsa .)}}]}"
        curl -s -o /dev/null -X POST -H 'Content-type: application/json' --data "$data" $SLACK_WEBHOOK
    fi
}

error_trap () {
    code=$?
    if [ $code != 0 ]; then
        builder_message "error($code): $1"
        if (( $+functions[release_failure_hint] )); then release_failure_hint; fi
        exit $code
    fi
}

# Run the command "$@", and again a minute apart, 5 times in all, while it ends
# at a Postgres lock bound (SQLSTATE 55P03): the migration that waited too long
# for its lock rolled back whole, and the next run goes on with it. The panic
# that ended the command decides, not an earlier line about a lock. Any other
# failure returns at once.
retry_lock_timeout () {
    local lock_timeout_log
    local -i attempt=1 code
    lock_timeout_log="$(mktemp)" || return 1
    while true; do
        "$@" 2>&1 | tee "$lock_timeout_log"
        code=${pipestatus[1]}
        if (( code == 0 || attempt == 5 )) ||
            [[ "$(grep -a '^panic: ' "$lock_timeout_log" | tail -n 1)" != *'(SQLSTATE 55P03)'* ]]; then
            break
        fi
        builder_message "warning: a migration waited too long for a lock and changed nothing (try ${attempt} of 5); it runs again in 60 s"
        attempt+=1
        sleep 60
    done
    rm -f "$lock_timeout_log"
    return $code
}

# Require concrete nonempty outputs even when a component reports success.
require_build_artifacts () {
    if [ "$#" -eq 0 ]; then
        builder_message "error: required build artifact set is empty"
        return 1
    fi
    local artifact
    for artifact in "$@"; do
        if [ ! -f "$artifact" ] || [ ! -s "$artifact" ]; then
            builder_message "error: required build artifact is missing or empty: $artifact"
            return 1
        fi
    done
}

# Refuse a Mac app that holds ur, its engine, its native Go compiler or its bundle. The app runs the
# sidecar in its own process (sidecar's DESIGN.md 18.4), and ur comes from its
# own release alone: a second one would run a second daemon on the person's
# files. The Linux and Windows packages are checked where they are made
# (all/linux/verify.sh, all/linux/build-flatpak-container.sh, windows/app/build.ps1).
require_no_ur () {
    local app="$1" found
    if [ ! -d "$app" ]; then
        builder_message "error: no app at $app to look for ur in"
        return 1
    fi
    # a folder ur alone is Urdu's
    found=$(find "$app" \( ! -type d \( -name ur -o -name ur-engine -o -name ur-go-tool \) -o -name ur.app -o -name ur-engine.app \) -print) || return $?
    if [ -n "$found" ]; then
        builder_message "error: ${app:t} holds ur, which no app ships: ${found//$'\n'/, }"
        return 1
    fi
}

# Refuse the given artifacts when one Go program in them links a URnetwork
# module at two major version paths, such as github.com/urnetwork/glog beside
# github.com/urnetwork/glog/v2026. Each copy runs its package init, and the
# second glog's flag registration panics as the library loads (2026.12.6
# Android). Arguments are files or directories, and zips are read entry by
# entry. all/golinkcheck reads the module info of executables, shared
# libraries, c-archives and wasm, and fails an argument holding no Go program.
# Each Go artifact is checked right after its stage, built or retained, before
# anything uploads, publishes or packages it.
go_link_check () {
    GOWORK=off GOFLAGS= go -C "$BUILD_HOME/all" run ./golinkcheck "${@:a}"
}

# The "Developer ID Application" identity that signs the macOS direct-download
# DMG, printed as its SHA-1 so codesign never sees an ambiguous name. Fails with
# a clear message when the signing keychains have none (the smoke expectation:
# `security find-identity -v -p codesigning | grep -q "Developer ID Application"`).
macos_developer_id_identity () {
    local identity
    identity=$(security find-identity -v -p codesigning | grep "Developer ID Application" | head -n 1 | awk '{ print $2 }')
    if [ ! "$identity" ]; then
        builder_message "error: no 'Developer ID Application' identity in the signing keychains, so the macOS direct-download DMG cannot be signed. Assemble ~/.identity-devid.p12 with all/make-apple-dist-identity.sh developer-id <developer-id-application.cer> (Account Holder creates the certificate) and rerun (REMOTEBUILD.md)" >&2
        return 1
    fi
    echo "$identity"
}

# The "Developer ID Installer" identity that signs ur's .pkg (REPO-M1-02), as
# its SHA-1. An installer certificate signs packages and not code, so it is not
# under the codesigning policy macos_developer_id_identity reads.
macos_developer_id_installer_identity () {
    local identity
    identity=$(security find-identity -v | grep "Developer ID Installer" | head -n 1 | awk '{ print $2 }')
    if [ ! "$identity" ]; then
        builder_message "error: no 'Developer ID Installer' identity in the signing keychains, so ur's .pkg cannot be signed. Import ~/.identity-installer.p12 (Account Holder creates the certificate; REMOTEBUILD.md) and rerun" >&2
        return 1
    fi
    echo "$identity"
}

# Developer ID provisioning profiles for the macOS direct-download build. The
# URnetworkDirect scheme signs MANUALLY (apple/app/ExportOptions-DeveloperID.plist
# is signingStyle manual with a provisioningProfiles map), so its xcodebuild
# archive/export never talk to the portal (no -allowProvisioningUpdates): the
# four Developer ID profiles must already be installed on the build host. They
# live in ~/.provisionprofiles/ (one .provisionprofile each, chmod 600) and are
# copied at startup (macos_install_provisioning_profiles) into Xcode's profile
# directory under their UUID. Required profiles, by their portal Name:
#   "URnetwork Download"              -> com.bringyour.urnetwork
#   "URnetwork Extension Download"    -> com.bringyour.urnetwork.extension
#   "URnetwork Split Tunnel Download" -> com.bringyour.urnetwork.splittunnel
#   "URnetwork Fill Download"         -> com.bringyour.urnetwork.fill
# To (re)generate one in the Apple developer portal: Certificates, Identifiers
# & Profiles -> Profiles -> + -> Distribution: "Developer ID" -> pick the App ID
# above -> pick the "Developer ID Application" certificate (the one assembled
# by all/make-apple-dist-identity.sh developer-id) -> name it exactly as above
# -> download the .provisionprofile into ~/.provisionprofiles/ on this host.
#   "ur Download"                     -> network.ur.cli (ur.app, REPO-M1-02)
# Profiles expire (yearly). The gate below (macos_require_direct_profiles)
# fails the build before anything is built when any profile is missing,
# expired, or was not issued for the Developer ID Application identity.
MACOS_DIRECT_PROFILE_NAMES=("URnetwork Download" "URnetwork Extension Download" "URnetwork Split Tunnel Download" "URnetwork Fill Download" "ur Download")
MACOS_PROFILES_SOURCE_DIR="$HOME/.provisionprofiles"
MACOS_PROFILES_INSTALL_DIR="$HOME/Library/Developer/Xcode/UserData/Provisioning Profiles"

# macos_profile_value <plist> <key> — one value of a decoded profile (empty when
# the key is missing; an array key prints its length)
macos_profile_value () {
    plutil -extract "$2" raw -o - "$1" 2>/dev/null
}

# macos_profile_problem <file> <plist-out> — decode a CMS-signed provisioning
# profile into <plist-out> and print why it is unusable: not a profile, no
# UUID/ExpirationDate, or expired. Prints nothing for a valid, unexpired one.
macos_profile_problem () {
    local profile="$1" plist="$2" uuid expires
    if ! security cms -D -i "$profile" > "$plist" 2>/dev/null; then
        echo "$profile is not a CMS-signed provisioning profile (security cms -D failed)"
        return
    fi
    uuid=$(macos_profile_value "$plist" UUID)
    expires=$(macos_profile_value "$plist" ExpirationDate)
    if [ ! "$uuid" ] || [ ! "$expires" ]; then
        echo "$profile decodes without a UUID/ExpirationDate, so it is not a provisioning profile"
        return
    fi
    if [[ ! "$expires" > "$(date -u +%Y-%m-%dT%H:%M:%SZ)" ]]; then
        echo "provisioning profile $profile (\"$(macos_profile_value "$plist" Name)\") expired on $expires"
        return
    fi
}

# macos_profile_signs_with <plist> <identity-sha1> — true when one of the
# profile's DeveloperCertificates is the certificate behind that identity
# (`security find-identity` prints the SHA-1 of the certificate DER).
macos_profile_signs_with () {
    local plist="$1" identity="$2" count i cert_sha1
    count=$(macos_profile_value "$plist" DeveloperCertificates)
    for (( i = 0; i < ${count:-0}; i++ )); do
        cert_sha1=$(macos_profile_value "$plist" "DeveloperCertificates.$i" | base64 -d 2>/dev/null | shasum -a 1 | awk '{ print toupper($1) }')
        if [ "$cert_sha1" = "$identity" ]; then
            return 0
        fi
    done
    return 1
}

# Install every ~/.provisionprofiles/*.provisionprofile into Xcode's profile
# directory as <UUID>.provisionprofile, failing on the first file that is not
# a valid, unexpired profile (the message names the file).
macos_install_provisioning_profiles () {
    local profile plist problem uuid
    plist=$(mktemp) || return 1
    mkdir -p "$MACOS_PROFILES_INSTALL_DIR" || { rm -f "$plist"; return 1; }
    for profile in "$MACOS_PROFILES_SOURCE_DIR"/*.provisionprofile(N); do
        problem=$(macos_profile_problem "$profile" "$plist")
        if [ "$problem" ]; then
            builder_message "error: $problem; regenerate it in the portal (see the provisioning profile note in all/run.sh) and replace it in $MACOS_PROFILES_SOURCE_DIR/"
            rm -f "$plist"
            return 1
        fi
        uuid=$(macos_profile_value "$plist" UUID)
        cp "$profile" "$MACOS_PROFILES_INSTALL_DIR/$uuid.provisionprofile" || { rm -f "$plist"; return 1; }
        echo "installed provisioning profile \"$(macos_profile_value "$plist" Name)\" ($uuid) from $profile"
    done
    rm -f "$plist"
}

# macos_require_direct_profiles <identity-sha1> — every MACOS_DIRECT_PROFILE_NAMES
# profile is installed, unexpired, and issued for the Developer ID Application
# identity that signs the build. A corrupt installed .provisionprofile fails
# outright; an expired or foreign-certificate copy of a required name only
# fails when no valid copy of that name is installed.
macos_require_direct_profiles () {
    local identity="$1" profile plist problem name
    local -A found problems
    plist=$(mktemp) || return 1
    for profile in "$MACOS_PROFILES_INSTALL_DIR"/*.provisionprofile(N); do
        problem=$(macos_profile_problem "$profile" "$plist")
        case "$problem" in
            *"security cms -D failed"*|*"not a provisioning profile"*)
                builder_message "error: $problem; remove it from $MACOS_PROFILES_INSTALL_DIR"
                rm -f "$plist"
                return 1
                ;;
        esac
        name=$(macos_profile_value "$plist" Name)
        [ "${MACOS_DIRECT_PROFILE_NAMES[(Ie)$name]}" != 0 ] || continue
        if [ ! "$problem" ] && ! macos_profile_signs_with "$plist" "$identity"; then
            problem="provisioning profile $profile (\"$name\") was not issued for the Developer ID Application identity $identity"
        fi
        if [ "$problem" ]; then
            problems[$name]="$problem"
        else
            found[$name]="$profile"
        fi
    done
    rm -f "$plist"
    for name in "${MACOS_DIRECT_PROFILE_NAMES[@]}"; do
        if [ "${found[$name]}" ]; then
            echo "provisioning profile \"$name\": ${found[$name]}"
        elif [ "${problems[$name]}" ]; then
            builder_message "error: ${problems[$name]}; regenerate it in the portal (see the provisioning profile note in all/run.sh), put it in $MACOS_PROFILES_SOURCE_DIR/ and rerun"
            return 1
        else
            builder_message "error: provisioning profile \"$name\" is not installed in $MACOS_PROFILES_INSTALL_DIR, so the macOS direct-download build cannot be signed. Download it from the portal into $MACOS_PROFILES_SOURCE_DIR/ (see the provisioning profile note in all/run.sh) and rerun"
            return 1
        fi
    done
}

# Mirror the existing Windows architecture plan, not a nullglob-derived subset.
require_windows_artifacts () {
    local output_directory="$1" version="$2" suffix
    local -a suffixes
    case "${WINDOWS_BUILD_ARCHITECTURES:-amd64,arm64}" in
        amd64,arm64) suffixes=(x64 arm64) ;;
        amd64) suffixes=(x64) ;;
        arm64) suffixes=(arm64) ;;
        *) builder_message "error: invalid Windows architecture plan"; return 2 ;;
    esac
    for suffix in "${suffixes[@]}"; do
        require_build_artifacts "$output_directory/URnetwork-$version-$suffix.msi" || return $?
    done
}

# The Authenticode signature on the Windows installers, made with osslsigncode
# on this host after the VM build and before release_complete, so the MSIs that
# BUILDER-SHA256SUMS lists and the release carries are the signed ones. The
# program files inside an MSI stay as the VM built them: signing those needs
# the key inside the VM (windows/app/build.ps1 -SignThumbprint).
#
# Until a certificate is configured this says so and skips: the MSIs then ship
# without an Authenticode signature, as before. Configured is one of
#   PKCS#11 (a hardware token, or a signing service's PKCS#11 module):
#     WINDOWS_CODESIGN_PKCS11_MODULE  the module's path
#     WINDOWS_CODESIGN_PKCS11_KEY     the key's pkcs11: URI
#     WINDOWS_CODESIGN_CERT           the certificate chain, PEM, leaf first
#     WINDOWS_CODESIGN_PASSWORD_FILE  a file with the PIN, if the module wants one
#   PKCS#12 (a key file; public CAs no longer issue these, so for tests):
#     WINDOWS_CODESIGN_PKCS12         the .p12 or .pfx
#     WINDOWS_CODESIGN_PASSWORD_FILE  a file with its password
# and, for either, both of
#     WINDOWS_CODESIGN_LEAF_SHA256    the signing certificate's SHA-256 (of its
#                                     DER, 64 lowercase hex): every signature
#                                     must verify as this certificate's
#     WINDOWS_CODESIGN_TIMESTAMP_URL  the CA's RFC 3161 timestamp server(s),
#                                     space-separated, tried in order
# Optional: WINDOWS_CODESIGN_CA_FILE and WINDOWS_CODESIGN_TSA_CA_FILE, the roots
# the signature and its timestamp verify with (default: osslsigncode's), and
# OSSLSIGNCODE, the program (default: osslsigncode on PATH; brew install
# osslsigncode). Once configured, a signature that cannot be made or verified
# stops the build before anything is published.
windows_codesign () {
    local output_directory="$1" tool="${OSSLSIGNCODE:-osslsigncode}" msi signed url
    local -a key_args timestamp_args verify_args msis
    if [[ -z "${WINDOWS_CODESIGN_PKCS11_MODULE:-}${WINDOWS_CODESIGN_PKCS11_KEY:-}${WINDOWS_CODESIGN_PKCS12:-}" ]]; then
        builder_message "windows code signing skipped: no certificate is configured (WINDOWS_CODESIGN_PKCS11_MODULE or WINDOWS_CODESIGN_PKCS12, see windows_codesign in all/run.sh); the MSIs ship without an Authenticode signature"
        return 0
    fi
    if [[ -n "${WINDOWS_CODESIGN_PKCS12:-}" ]]; then
        if [[ -n "${WINDOWS_CODESIGN_PKCS11_MODULE:-}${WINDOWS_CODESIGN_PKCS11_KEY:-}" ]]; then
            builder_message "error: windows code signing: configure PKCS#11 or PKCS#12, not both"
            return 2
        fi
        if [[ ! -r "$WINDOWS_CODESIGN_PKCS12" || ! -r "${WINDOWS_CODESIGN_PASSWORD_FILE:-}" ]]; then
            builder_message "error: windows code signing: WINDOWS_CODESIGN_PKCS12 and WINDOWS_CODESIGN_PASSWORD_FILE must be readable files"
            return 2
        fi
        key_args=(-pkcs12 "$WINDOWS_CODESIGN_PKCS12" -readpass "$WINDOWS_CODESIGN_PASSWORD_FILE")
    else
        if [[ ! -r "${WINDOWS_CODESIGN_PKCS11_MODULE:-}" || "${WINDOWS_CODESIGN_PKCS11_KEY:-}" != pkcs11:* || ! -r "${WINDOWS_CODESIGN_CERT:-}" ]]; then
            builder_message "error: windows code signing: PKCS#11 needs WINDOWS_CODESIGN_PKCS11_MODULE (a readable module), WINDOWS_CODESIGN_PKCS11_KEY (a pkcs11: URI) and WINDOWS_CODESIGN_CERT (a readable PEM chain)"
            return 2
        fi
        key_args=(-pkcs11module "$WINDOWS_CODESIGN_PKCS11_MODULE" -key "$WINDOWS_CODESIGN_PKCS11_KEY" -certs "$WINDOWS_CODESIGN_CERT")
        if [[ -n "${WINDOWS_CODESIGN_PASSWORD_FILE:-}" ]]; then
            key_args+=(-readpass "$WINDOWS_CODESIGN_PASSWORD_FILE")
        fi
    fi
    if [[ ! "${WINDOWS_CODESIGN_LEAF_SHA256:-}" =~ '^[0-9a-f]{64}$' ]]; then
        builder_message "error: windows code signing: WINDOWS_CODESIGN_LEAF_SHA256 must be the certificate's SHA-256, 64 lowercase hex"
        return 2
    fi
    for url in ${=WINDOWS_CODESIGN_TIMESTAMP_URL:-}; do
        if [[ "$url" != http://* && "$url" != https://* ]]; then
            builder_message "error: windows code signing: $url is not an http(s) timestamp server"
            return 2
        fi
        timestamp_args+=(-ts "$url")
    done
    if (( ${#timestamp_args} == 0 )); then
        builder_message "error: windows code signing: WINDOWS_CODESIGN_TIMESTAMP_URL must name the CA's RFC 3161 timestamp server"
        return 2
    fi
    if ! command -v "$tool" > /dev/null; then
        builder_message "error: windows code signing: $tool is not installed (brew install osslsigncode)"
        return 2
    fi
    verify_args=(-require-leaf-hash "sha256:$WINDOWS_CODESIGN_LEAF_SHA256" -ignore-cdp)
    if [[ -n "${WINDOWS_CODESIGN_CA_FILE:-}" ]]; then verify_args+=(-CAfile "$WINDOWS_CODESIGN_CA_FILE"); fi
    if [[ -n "${WINDOWS_CODESIGN_TSA_CA_FILE:-}" ]]; then verify_args+=(-TSA-CAfile "$WINDOWS_CODESIGN_TSA_CA_FILE"); fi
    msis=("$output_directory"/*.msi(N))
    if (( ${#msis} == 0 )); then
        builder_message "error: windows code signing: no MSI in $output_directory"
        return 2
    fi
    for msi in "${msis[@]}"; do
        # signed beside it, then moved over it only once it verifies
        signed="$msi.signing"
        rm -f "$signed" "$signed.log"
        if ! "$tool" sign "${key_args[@]}" -h sha256 -add-msi-dse -n URnetwork -i https://ur.io \
                "${timestamp_args[@]}" -in "$msi" -out "$signed" > "$signed.log" 2>&1; then
            builder_message "error: windows code signing: signing ${msi:t} failed: $(tail -n 3 "$signed.log")"
            rm -f "$signed" "$signed.log"
            return 1
        fi
        if ! "$tool" verify "${verify_args[@]}" -in "$signed" >> "$signed.log" 2>&1; then
            builder_message "error: windows code signing: the signature on ${msi:t} does not verify as WINDOWS_CODESIGN_LEAF_SHA256's certificate: $(tail -n 3 "$signed.log")"
            rm -f "$signed" "$signed.log"
            return 1
        fi
        if ! mv -f "$signed" "$msi"; then
            rm -f "$signed" "$signed.log"
            return 1
        fi
        rm -f "$signed.log"
        builder_message "windows code signing: signed and verified ${msi:t}"
    done
}

# Every selected Linux role/architecture and the existing single Flatpak are required.
require_linux_artifacts () {
    local output_directory="$1" version="$2" architecture package_arch role flatpak_arch
    local -a architectures roles
    architectures=(${=${ARCHES:-amd64 arm64}})
    roles=(${=${ROLES:-daemon gui}})
    if [ "${#architectures}" -eq 0 ] || [ "${#roles}" -eq 0 ]; then
        builder_message "error: empty Linux build plan"
        return 2
    fi
    for architecture in "${architectures[@]}"; do
        case "$architecture" in
            amd64) package_arch=x86_64 ;;
            arm64) package_arch=aarch64 ;;
            *) builder_message "error: invalid Linux architecture plan"; return 2 ;;
        esac
        for role in "${roles[@]}"; do
            case "$role" in
                daemon)
                    require_build_artifacts \
                        "$output_directory/urnetwork-daemon_${version}_${architecture}.deb" \
                        "$output_directory/urnetwork-daemon-${version}-${architecture}.install.tar.gz" \
                        "$output_directory/urnetwork-daemon-${version}.${package_arch}.rpm" \
                        "$output_directory/urnetwork-daemon-${version}-${package_arch}.pkg.tar.zst" || return $?
                    ;;
                gui)
                    # No .AppImage.zsync: the AppImage embeds no update information
                    # (linux/packaging/make-appimage.sh); the GUI updates through its
                    # in-app checker against the stable urnetwork/linux releases.
                    require_build_artifacts \
                        "$output_directory/URnetwork-${version}-${architecture}.AppImage" || return $?
                    ;;
                *) builder_message "error: invalid Linux role plan"; return 2 ;;
            esac
        done
    done
    flatpak_arch="${ARCH:-}"
    if [ -z "$flatpak_arch" ]; then
        case "$(uname -m)" in
            x86_64) flatpak_arch=amd64 ;;
            aarch64|arm64) flatpak_arch=arm64 ;;
            *) builder_message "error: unsupported Flatpak build host"; return 2 ;;
        esac
    fi
    case "$flatpak_arch" in
        amd64|arm64) ;;
        *) builder_message "error: invalid Flatpak architecture plan"; return 2 ;;
    esac
    require_build_artifacts "$output_directory/URnetwork-${version}-${flatpak_arch}.flatpak"
}

# ur's 14 release artifacts (DESIGN.md §4.10; plan-REPO-small-readings #9), from
# all/ur/artifacts.txt, the one table, with {version} filled.
ur_artifact_names () {
    local template table="$BUILD_HOME/all/ur/artifacts.txt"
    if [ ! -r "$table" ]; then
        builder_message "error: the ur artifact table $table is not readable"
        return 1
    fi
    while IFS= read -r template; do
        [[ -z "$template" || "$template" == \#* ]] && continue
        print -r -- "${template//\{version\}/$1}"
    done < "$table"
}

# Every ur artifact of the table, each nonempty.
require_ur_artifacts () {
    local output_directory="$1" version="$2" name
    local -a names
    names=("${(@f)$(ur_artifact_names "$version")}") || return 1
    if [ "${#names}" -ne 14 ]; then
        builder_message "error: the ur artifact table names ${#names} files, and six targets make 14"
        return 2
    fi
    for name in "${names[@]}"; do
        require_build_artifacts "$output_directory/$name" || return $?
    done
}

# The sidecar commit ur is built from, which ur-release.json names so that
# anyone can build a release again (owner decision 1149): the checkout's HEAD,
# with no tracked file different from it.
ur_release_commit () {
    local commit changed
    commit=$(git -C "$BUILD_HOME/sidecar" rev-parse --verify 'HEAD^{commit}') || return 1
    changed=$(git -C "$BUILD_HOME/sidecar" diff --name-only HEAD --) || return 1
    if [ -n "$changed" ]; then
        builder_message "error: these files of sidecar are not as commit $commit has them, so nobody could build this ur again: ${changed//$'\n'/, }" >&2
        return 1
    fi
    print -r -- "$commit"
}

# ur's step needs its scripts and sidecar's cli build before hours of other
# work, so a release that cannot ship ur stops at its start.
ur_release_preflight () {
    local script file
    for script in build-ur.sh build-ur-macos.sh build-ur-linux.sh build-ur-windows.sh ur/distro-smoke.sh macos-notarize.zsh; do
        if [ ! -x "$BUILD_HOME/all/$script" ] && [[ "$script" != *.zsh || ! -r "$BUILD_HOME/all/$script" ]]; then
            builder_message "error: all/$script is missing or not executable, so ur cannot be released"
            return 1
        fi
    done
    if [ "$(ur_artifact_names 0.0.0-0 | wc -l | tr -d ' ')" != 14 ]; then
        builder_message "error: all/ur/artifacts.txt does not name ur's 14 artifacts"
        return 1
    fi
    if ! grep -q '^build:' "$BUILD_HOME/sidecar/cli/Makefile" 2>/dev/null; then
        builder_message "error: sidecar/cli/Makefile has no build target, so ur cannot be built"
        return 1
    fi
    # ur and the desktop apps ship with their local engine (sidecar DESIGN-COMPUTE 6.5), whose files are made and signed
    # before a release and pinned in sidecar. A file off its pin would run nowhere.
    if [[ ! -d "${UR_ENGINE_FILES_DIR:-}" ]]; then
        builder_message "error: UR_ENGINE_FILES_DIR names no folder with the local engine's signed libraries, so ur would run no local model"
        return 1
    fi
    if ! (cd "$BUILD_HOME/sidecar" && GOWORK=off GOFLAGS=-mod=readonly go run ./cmd/enginefiles -manifest infer_manifest.json -dir "$UR_ENGINE_FILES_DIR"); then
        builder_message "error: UR_ENGINE_FILES_DIR has not the libraries that sidecar's infer_manifest.json pins"
        return 1
    fi
    # the phones' and the Mac app's, which their own builds hold to their pins much later
    for file in apple/CLiteRTLM.xcframework.zip apple/CLiteRTLM_mac.xcframework.zip android/arm64/liblitert-lm.so; do
        if [[ ! -s "$UR_ENGINE_FILES_DIR/$file" ]]; then
            builder_message "error: UR_ENGINE_FILES_DIR has no $file, so an app would run no local model"
            return 1
        fi
    done
    # own cloud (build/cloud/README.md): a version whose apps can't make a computer there is a test version
    if [[ ! -d "${UR_CLOUD_IMAGES:-}" ]]; then
        builder_message "error: UR_CLOUD_IMAGES names no folder for the cloud images, without which this is no release"
        return 1
    fi
    if ! zsh "$BUILD_HOME/cloud/release-check.zsh" source "$BUILD_HOME/sidecar"; then
        builder_message "error: sidecar's own-cloud values or prices are not a release's"
        return 1
    fi
}

# Every app, ur and the site's programs carry the newest signed list of providers (sidecar DESIGN-COMPUTE §5.4), and a
# device never takes an older one. Without it they build and start as well, but with no list of their own, so a release
# without one stops here: before anything is built, and before a version is allocated.
compute_policy_step="sign the list in factury/release (go run . compute-policy run --apply) and run the command it prints, which commits the list to sidecar's main; then start the release again"
compute_policy_preflight () {
    local name file
    for name in compute-policy.json compute-policy.json.sig; do
        file="$BUILD_HOME/sidecar/attest_policy_release/$name"
        if [[ ! -f "$file" || -L "$file" || ! -s "$file" ]]; then
            builder_message "error: sidecar/attest_policy_release/$name, the signed list of providers that the apps carry, is missing or empty: $compute_policy_step"
            return 1
        fi
        if ! git -C "$BUILD_HOME/sidecar" cat-file -e "HEAD:attest_policy_release/$name" 2>/dev/null ||
            ! git -C "$BUILD_HOME/sidecar" diff --quiet HEAD -- "attest_policy_release/$name"; then
            builder_message "error: sidecar/attest_policy_release/$name, the signed list of providers that the apps carry, is not the one on sidecar's main: $compute_policy_step"
            return 1
        fi
    done
}
# Whether a device would take that list today: signed by the release's keys or the build machine's, and not ended.
compute_policy_check () {
    if ! (cd "$BUILD_HOME/server/sidecarctl" && GOWORK=off GOFLAGS= CGO_ENABLED=0 go run -trimpath . compute policy verify \
        "$BUILD_HOME/sidecar/attest_policy_release/compute-policy.json"); then
        builder_message "error: no device would take sidecar/attest_policy_release/compute-policy.json, the list of providers that the apps carry: $compute_policy_step"
        return 1
    fi
}

export BUILD_HOME=`realpath ..`
# shellcheck source=all/go-mips-env.sh
source "$BUILD_HOME/all/go-mips-env.sh"
export BUILD_ENV=main
export BUILD_SED=gsed
# -S/--fail-with-body: stay quiet on success, but on HTTP >= 400 fail with a
# non-zero exit (so error_trap fires) while still printing the response body and
# the curl error line. Without this, API errors (e.g. an expired GITHUB_API_KEY
# returning 401) are swallowed and the release silently fails to upload/publish.
export BUILD_CURL=(curl -s -S -L --fail-with-body)
export BRINGYOUR_HOME=`realpath ..`
if [ ! "$STAGE_SECONDS" ]; then
    export STAGE_SECONDS=60
fi
source "$BUILD_HOME/all/release-checkpoints.zsh"
source "$BUILD_HOME/all/ip-databases.zsh"
source "$BUILD_HOME/all/skill-pack.zsh"
error_trap 'load release checkpoints'
source "$BUILD_HOME/all/release-preflight.zsh"
error_trap 'load read-only deployment preflight'
source "$BUILD_HOME/all/release-hold.zsh"
error_trap 'load release hold'
export SDK_PACKAGE_CHANNEL="${SDK_PACKAGE_CHANNEL:-nightly}"
sdk_package_stage () {
    go -C "$BUILD_HOME/sdk/packaging" run . release "$1"
}
export FDROID_VERSION_CODE_OFFSETS="${FDROID_VERSION_CODE_OFFSETS:-0 2 3}"
export ANDROID_NDK_HOME="$ANDROID_HOME/ndk/29.0.14206865"

# Release branches refer to versioned URnetwork modules by the tag this run has
# just pushed. Those repositories are private, so neither proxy.golang.org nor
# sum.golang.org can resolve a new tag anonymously. Keep the authentication
# setup process-local: tell Go which module namespaces are private and make the
# HTTPS URLs emitted by Go's VCS resolver use the SSH credentials already
# required for every build checkout. GIT_CONFIG_COUNT composes with any caller
# configuration instead of mutating the builder's global git config.
configure_private_go_modules () {
    local git_config_count="${GIT_CONFIG_COUNT:-0}"
    if [[ ! "$git_config_count" =~ '^[0-9]+$' ]]; then
        echo "GIT_CONFIG_COUNT must be a non-negative integer, got: $git_config_count" >&2
        return 1
    fi
    local setting value namespace key_name value_name found
    integer index
    # Preserve caller patterns verbatim, adding only missing exact prefixes.
    # Reapplying setup must not change the effective Go input sealed earlier.
    for setting in GOPRIVATE GONOPROXY GONOSUMDB; do
        value="${(P)setting:-}"
        for namespace in github.com/urnetwork github.com/urfoundation; do
            case ",$value," in
                *",$namespace,"*) ;;
                *) value="${value:+$value,}$namespace" ;;
            esac
        done
        export "$setting=$value"
    done
    for namespace in urnetwork urfoundation; do
        found=0
        for (( index=0; index<git_config_count; index++ )); do
            key_name="GIT_CONFIG_KEY_$index"
            value_name="GIT_CONFIG_VALUE_$index"
            if [[ "${(P)key_name:-}" = "url.ssh://git@github.com/$namespace/.insteadOf" &&
                  "${(P)value_name:-}" = "https://github.com/$namespace/" ]]; then
                found=1
                break
            fi
        done
        if (( ! found )); then
            export "GIT_CONFIG_KEY_${git_config_count}=url.ssh://git@github.com/$namespace/.insteadOf"
            export "GIT_CONFIG_VALUE_${git_config_count}=https://github.com/$namespace/"
            (( git_config_count += 1 ))
        fi
    done
    export GIT_CONFIG_COUNT="$git_config_count"
}
# Fresh preparation seals these effective settings. Resume must establish the
# same process-local inputs before ANY validation; never normalize the journal.
configure_private_go_modules
error_trap 'private Go module access configuration'

if [[ -n "${BUILD_RESUME:-}" ]]; then
    [[ "$BUILD_RESUME" =~ '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' ]] || exit 64
    export EXTERNAL_WARP_VERSION="$BUILD_RESUME"
    export WARP_VERSION_BASE="${BUILD_RESUME%-*}"
    export WARP_VERSION_CODE="${BUILD_RESUME##*-}"
    export WARP_VERSION="$WARP_VERSION_BASE+$WARP_VERSION_CODE"
    export EXTENSION_VERSION="$WARP_VERSION_BASE"
    GO_MOD_VERSION="${WARP_VERSION_BASE%%.*}"
    if [[ "$GO_MOD_VERSION" = 0 || "$GO_MOD_VERSION" = 1 ]]; then
        GO_MOD_SUFFIX=''
    else
        GO_MOD_SUFFIX="/v$GO_MOD_VERSION"
    fi
    export BUILD_NOTES_DIR="$BUILD_HOME/changelogs"
    export BUILD_NOTES_PREFIX="$WARP_VERSION_CODE"
    export BUILD_CHANGELOG_FULL="$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Full.md"
    export SDK_PACKAGE_VERSION="$EXTERNAL_WARP_VERSION"
    release_state validate
    error_trap 'validate immutable release before resume'
    python3 -B "$BUILD_HOME/all/check-node-versions.py" "$BUILD_HOME" "$WARP_HOME/mmm"
    error_trap 'component Node versions before resume'
    windows_stage_state=$(release_state stage-state windows)
    error_trap 'read verified Windows checkpoint state'
    if [[ "$windows_stage_state" != complete ]]; then
        bash "$BUILD_HOME/all/windows/preflight.sh"
        error_trap 'Windows image readiness before resume'
    fi
    export PATH="$BUILD_HOME/warp/warpctl/build/darwin/arm64:$PATH"
fi


# Per-run apple signing keychain (BUILD_APPLE_IDENTITY; see the header note and
# REMOTEBUILD.md option 1). Runs before any long work so a signing problem fails
# the build in seconds, not an hour in. The BUILD_TEST block below re-arms this
# cleanup when it swaps the EXIT trap.
cleanup_apple_identity () {
    if [ "$APPLE_IDENTITY_KC" ]; then
        echo "$APPLE_IDENTITY_ORIG_KEYCHAINS" | xargs security list-keychains -d user -s
        security delete-keychain "$APPLE_IDENTITY_KC" 2>/dev/null
        APPLE_IDENTITY_KC=""
    fi
}
APPLE_IDENTITY_KC=""
if [ "$BUILD_APPLE_IDENTITY" ]; then
    if [ ! -f ~/.identity.p12 ] || [ ! -f ~/.p12-pw ]; then
        builder_message 'BUILD_APPLE_IDENTITY is set but ~/.identity.p12 / ~/.p12-pw is missing (see REMOTEBUILD.md)'
        exit 1
    fi
    # sweep a stale keychain left by a killed run (this also drops it from the
    # search list), then capture the search list to restore on exit
    security delete-keychain "$HOME/Library/Keychains/build.keychain-db" 2>/dev/null
    APPLE_IDENTITY_ORIG_KEYCHAINS=`security list-keychains -d user`
    APPLE_IDENTITY_KC="$HOME/Library/Keychains/build.keychain-db"
    # throwaway keychain, throwaway password -- nothing stored
    APPLE_IDENTITY_KC_PW=`openssl rand -base64 24`
    trap cleanup_apple_identity EXIT
    security create-keychain -p "$APPLE_IDENTITY_KC_PW" "$APPLE_IDENTITY_KC" &&
        security set-keychain-settings -lut 21600 "$APPLE_IDENTITY_KC" &&
        security unlock-keychain -p "$APPLE_IDENTITY_KC_PW" "$APPLE_IDENTITY_KC"
    error_trap 'apple identity keychain create'
    # import every identity on the box (~/.identity.p12 plus optional extras
    # like ~/.identity-dist.p12 / ~/.identity-installer.p12 /
    # ~/.identity-devid.p12 — all share the ~/.p12-pw passphrase; see
    # all/make-apple-dist-identity.sh). The archive signs with Apple
    # Development; the store export additionally needs Apple Distribution (and
    # Mac Installer Distribution for the macOS .pkg) when cloud signing is
    # unavailable; the macOS direct-download DMG needs Developer ID
    # Application (find-identity below must list it, see
    # macos_developer_id_identity).
    for identity_p12 in "$HOME"/.identity*.p12; do
        security import "$identity_p12" -P "$(cat ~/.p12-pw)" -f pkcs12 \
            -T /usr/bin/codesign -T /usr/bin/security \
            -T /usr/bin/productbuild -T /usr/bin/productsign \
            -k "$APPLE_IDENTITY_KC"
        error_trap "apple identity keychain import $(basename "$identity_p12")"
    done
    # set-key-partition-list silently no-ops when the key is not in the targeted
    # keychain, so prove the import landed first (macOS 26 gotcha, REMOTEBUILD.md)
    security find-identity -v -p codesigning "$APPLE_IDENTITY_KC" | grep -q F7RQ5ZZ798
    error_trap 'apple identity missing from build keychain'
    security set-key-partition-list -S apple-tool:,apple: -s -k "$APPLE_IDENTITY_KC_PW" "$APPLE_IDENTITY_KC" > /dev/null
    error_trap 'apple identity partition list'
    # record what landed, so a missing distribution identity is obvious in the log
    security find-identity -v "$APPLE_IDENTITY_KC"
    echo "$APPLE_IDENTITY_ORIG_KEYCHAINS" | xargs security list-keychains -d user -s "$APPLE_IDENTITY_KC"
    error_trap 'apple identity keychain search list'
    # prove signing works in THIS session before spending an hour building
    APPLE_IDENTITY_SMOKE=$(mktemp "$WARP_HOME/.release-checkpoints/.apple-signing.XXXXXXXX")
    error_trap 'apple identity private smoke-test file'
    echo x > "$APPLE_IDENTITY_SMOKE" &&
        codesign -f -s "Apple Development: Product Builder (F7RQ5ZZ798)" "$APPLE_IDENTITY_SMOKE"
    error_trap 'apple identity codesign smoke test'
    rm -f "$APPLE_IDENTITY_SMOKE"
fi

# The macOS direct-download build signs manually with Developer ID profiles
# from ~/.provisionprofiles/ (see the provisioning profile note above). Install
# them into Xcode's profile directory now, validating each file.
macos_install_provisioning_profiles
error_trap 'macos direct: provisioning profile install'

# The macOS direct-download DMG (Apple section below) is signed with a
# "Developer ID Application" identity: ~/.identity-devid.p12 imported above,
# or one already in the login keychain. Prove it is present, and that every
# Developer ID profile is installed for it, before spending hours on the
# builds ahead of it.
MACOS_DIRECT_IDENTITY=$(macos_developer_id_identity)
error_trap 'macos direct: Developer ID Application identity'
macos_require_direct_profiles "$MACOS_DIRECT_IDENTITY"
error_trap 'macos direct: Developer ID provisioning profiles'
# ur's .pkg (REPO-M1-02) is signed with a "Developer ID Installer" identity;
# its bundle takes the Application identity and the `ur Download` profile
# proved just above.
UR_INSTALLER_IDENTITY=$(macos_developer_id_installer_identity)
error_trap 'ur: Developer ID Installer identity'


git_main () {
    branch_name=main
    if [ $1 ]; then
        branch_name=$1
    fi
    git diff --quiet && git diff --cached --quiet && git checkout $branch_name && git pull --recurse-submodules
}

# git_index_take_main <index> <commit> <path>...: in that index, each path is
# what it is in the commit, or gone if the commit doesn't have it.
git_index_take_main () {
    local index="$1" commit="$2" kept_path entry
    shift 2
    for kept_path in "$@"; do
        GIT_INDEX_FILE="$index" git update-index --force-remove -- "$kept_path" || return $?
        entry=$(git --literal-pathspecs ls-tree "$commit" -- "$kept_path") || return $?
        [[ -z "$entry" ]] || print -r -- "$entry" | GIT_INDEX_FILE="$index" git update-index --index-info || return $?
    done
}

# Push one generated commit to main without taking remote changes into this
# checkout, which stays on the exact commit the run checked. When main has moved,
# a temporary index combines the two and a merge commit goes to main; both
# histories stay and main is never rewritten.
#
# Without an option the paths must reach main as generated (config's databases,
# lists and template ids): the checkout must be clean, a remote change to the same
# paths fails, and the push is retried once.
#
# With --main-wins a remote change to the same path stays on main, and only this
# release uses the generated one. For what the next run generates again (connect's
# tables, the apps' strings) or what is a pin of this release (the build
# repository's own commits). So a push to main while a release runs neither stops
# it nor gets into it. Other work in the checkout is left alone. When main moves
# again before the merge is pushed, a new one is made, up to five.
git_push_generated_paths () (
    local generated_head generated_base remote_head integration_tree integration_head
    local temporary_index_dir='' temporary_index generated_path message
    local main_wins='' retries=1 push_result=1
    local -a excluded_paths kept_paths
    if [[ "${1:-}" = --main-wins ]]; then
        main_wins=yes
        retries=5
        shift
    fi
    [[ $# -gt 0 && "$(git symbolic-ref --short HEAD)" = main ]] || return 1
    [[ -n "$main_wins" || -z "$(git status --porcelain)" ]] || return 1
    generated_head=$(git rev-parse HEAD) || return $?
    generated_base=$(git rev-parse HEAD^) || return $?
    [[ "$(git rev-list --parents -n 1 HEAD | awk '{print NF}')" = 2 ]] || return 1
    excluded_paths=()
    for generated_path in "$@"; do excluded_paths+=(":(exclude)$generated_path"); done
    git diff --quiet "$generated_base" "$generated_head" -- . "${excluded_paths[@]}" || return 1
    if git push origin HEAD:refs/heads/main; then return 0; fi
    temporary_index_dir=$(mktemp -d "${TMPDIR:-/tmp}/release-config-index.XXXXXXXX") || return $?
    trap 'rm -rf -- "$temporary_index_dir"' EXIT
    temporary_index="$temporary_index_dir/index"
    while (( retries-- > 0 )); do
        git fetch --no-tags --no-recurse-submodules origin main || return $?
        remote_head=$(git rev-parse FETCH_HEAD) || return $?
        # A lost successful response is safe to acknowledge without another push.
        if git merge-base --is-ancestor "$generated_head" "$remote_head"; then
            [[ -n "$main_wins" ]] || git diff --quiet "$generated_head" "$remote_head" -- "$@"
            return $?
        fi
        if [[ -n "$main_wins" ]]; then
            # an earlier run can have left a commit here that main never got
            generated_base=$(git merge-base "$generated_head" "$remote_head") || return $?
            message="Merge \"$(git log -1 --format=%s "$generated_head")\" beside newer commits on main"
        else
            git merge-base --is-ancestor "$generated_base" "$remote_head" || return 1
            if ! git diff --quiet "$generated_base" "$remote_head" -- "$@"; then
                print -u2 -- 'Generated config paths changed remotely; publication requires manual reconciliation'
                return 1
            fi
            message='Merge generated release config with concurrent updates'
        fi
        # read-tree's default trivial merge leaves one-sided deletions unmerged,
        # even when the other tree equals the base. Resolve those unchanged-side
        # deletions; competing generated paths were rejected above or stay as
        # main has them.
        rm -f -- "$temporary_index"
        GIT_INDEX_FILE="$temporary_index" git read-tree -m --aggressive "$generated_base" "$remote_head" "$generated_head" || return $?
        if [[ -n "$main_wins" ]]; then
            kept_paths=(${(0)"$(GIT_INDEX_FILE="$temporary_index" git diff --name-only --diff-filter=U -z --cached)"})
            if (( ${#kept_paths} > 0 )); then
                git_index_take_main "$temporary_index" "$remote_head" "${kept_paths[@]}" || return $?
            fi
        fi
        integration_tree=$(GIT_INDEX_FILE="$temporary_index" git write-tree) || return $?
        integration_head=$(git commit-tree "$integration_tree" -p "$remote_head" -p "$generated_head" \
            -m "$message") || return $?
        if git push origin "${integration_head}:refs/heads/main"; then
            if (( ${#kept_paths} > 0 )); then
                builder_message "note: \`${PWD:t}\` main changed ${(j:, :)kept_paths} while this release ran. Main keeps that, the release uses its own."
            fi
            return 0
        else
            push_result=$?
        fi
    done
    return $push_result
)

# A pull that drops a submodule cannot remove its checkout (git will not rmdir
# a populated directory), and the leftover is an untracked nested repository
# that the release commit's `git add .` records again as a gitlink with no
# .gitmodules entry, after which every `git submodule update --init` fails.
# elements went that way: dropped in c1442ac, put back by release fbd5a5c and
# removed again by hand in 045eb15. Delete such a leftover the way git's own
# submodule removal does: only a clean checkout whose git directory is this
# repository's modules/<name>, and that git directory stays, so no commit is
# lost. A leftover with local changes fails the step for a person to look at.
remove_retired_submodule_checkouts () {
    local build_home="$1" modules_dir checkout name gitdir changes
    local -a listed_paths
    [ -n "$build_home" ] || return 2
    modules_dir=$(git -C "$build_home" rev-parse --absolute-git-dir) || return $?
    modules_dir="${modules_dir:A}/modules"
    if [ -f "$build_home/.gitmodules" ]; then
        listed_paths=(${(f)"$(git config --file "$build_home/.gitmodules" --get-regexp '^submodule\..*\.path$' | awk '{print $2}')"})
    fi
    for checkout in "$build_home"/*(N/); do
        name=${checkout:t}
        [ -f "$checkout/.git" ] || continue
        [ "${listed_paths[(Ie)$name]}" = 0 ] || continue
        [ -z "$(git -C "$build_home" ls-files -- "$name")" ] || continue
        gitdir=$(git -C "$checkout" rev-parse --absolute-git-dir 2>/dev/null) || continue
        gitdir=${gitdir:A}
        [[ "$gitdir" = "$modules_dir"/* ]] || continue
        changes=$(git -C "$checkout" status --porcelain) || return $?
        if [ "$changes" ]; then
            builder_message "error: $checkout is the checkout of a submodule that .gitmodules no longer lists, and it has local changes. Save what you need, delete the directory and rerun."
            return 1
        fi
        rm -rf -- "$checkout" || return $?
        echo "removed the checkout of retired submodule $name (its git directory stays at $gitdir)"
    done
}

# What the apps, ur and ur.io build Go apps with (sidecar DESIGN-COMPUTE.md 58.3): the folder go-apps, with
# the compiler as wasm and the library. ur gets both inside itself. Made once, in the preparation below, and taken from here by all of them.
export UR_GO_APPS_DIR="${BUILD_OUT:-$BUILD_HOME/out}/go-apps"
# Whether the iPhone's and iPad's app has them (owner's decision 1351): UR_PHONE_GO_APPS=NO leaves them out, in case App
# Review refuses them. The other apps always have them.
export UR_PHONE_GO_APPS="${UR_PHONE_GO_APPS:-YES}"
# Each repository's part in it has to be there before the hours of work, and before anything is pushed.
go_apps_preflight () {
    local part
    # Xcode takes any other value, "no" and "0" too, as YES
    if [[ "${UR_PHONE_GO_APPS:-YES}" != (YES|NO) ]]; then
        builder_message "error: UR_PHONE_GO_APPS is ${UR_PHONE_GO_APPS}; it can be YES or NO"
        return 1
    fi
    if ! grep -q '^go-apps:' "$BUILD_HOME/sidecar/cli/Makefile" 2>/dev/null; then
        builder_message "error: sidecar/cli/Makefile has no go-apps target, so no app could build Go apps"
        return 1
    fi
    if ! grep -q '^GO_APPS ' "$BUILD_HOME/sidecar/cli/Makefile"; then
        builder_message "error: sidecar/cli/Makefile takes no GO_APPS, so ur would come without the compiler of Go apps"
        return 1
    fi
    for part in "$BUILD_HOME/sdk/goapp/pack.mjs" "$WARP_HOME/mmm/ur.io/react/scripts/stage-go-toolchain.mjs" \
        "$WARP_HOME/mmm/ur.io/react/src/app/sidecar/connection/goAppToolchain.gen.js"; do
        if [[ ! -s "$part" ]]; then
            builder_message "error: $part is missing, so no app could build Go apps: its repository's main lacks that part"
            return 1
        fi
    done
}
go_apps_build () {
    rm -rf "$UR_GO_APPS_DIR" &&
    mkdir -p "$UR_GO_APPS_DIR" &&
    make -C "$BUILD_HOME/sidecar/cli" go-apps OUT="$UR_GO_APPS_DIR" &&
    (cd "$UR_GO_APPS_DIR" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 shasum -a 256 > SHA256SUMS)
}
# A resumed release goes on with the files it began with, or not at all.
go_apps_check () {
    [[ -s "$UR_GO_APPS_DIR/go-apps/manifest.json" ]] && (cd "$UR_GO_APPS_DIR" && shasum -a 256 --status -c SHA256SUMS)
}
# Puts the compiler and the library into a phone's or a Mac's app; the script holds each file to the toolchain's own list.
go_apps_pack () {
    node "$BUILD_HOME/sdk/goapp/pack.mjs" "$UR_GO_APPS_DIR/go-apps" "$1"
}
# F-Droid builds the github APK again from the tag and compares it byte for byte, so that one goes without (owner's decision
# 1265). Git ignores what go_apps_pack wrote, and this takes just that away.
go_apps_unpack () {
    git -C "$BUILD_HOME/android" clean -qfdX -- app/app/goapp/goapp
}
# The archived iPhone app has the toolchain, or with UR_PHONE_GO_APPS=NO nothing of it.
go_apps_in_ios_app () {
    if [[ ! -d "$1" ]]; then
        print -u2 -- "ERROR: there is no app at $1"
        return 1
    fi
    case "${UR_PHONE_GO_APPS:-YES}" in
        YES) [[ -s "$1/goapp/manifest.json.z" ]] && return 0 ;;
        NO) [[ ! -e "$1/goapp" ]] && return 0 ;;
    esac
    print -u2 -- "ERROR: with UR_PHONE_GO_APPS=${UR_PHONE_GO_APPS:-YES}, the toolchain of Go apps in $1 is not as it should be"
    return 1
}
# An APK holds the compiler once, or with "none" it doesn't.
go_apps_in_apk () {
    local names count
    names=$(unzip -Z1 "$1") || return 1
    count=$(print -r -- "$names" | grep -c '^assets/goapp/go-tool\.wasm\.z$')
    case "${2:-one}:$count" in
        one:1 | none:0) return 0 ;;
        *) print -u2 -- "ERROR: $1 holds $count compilers of Go apps"; return 1 ;;
    esac
}

if [[ -z "${BUILD_RESUME:-}" ]]; then
(cd $WARP_HOME/config && git_main)
error_trap 'pull warp config'
(cd $WARP_HOME/vault && git_main)
error_trap 'pull warp vault'
(cd $WARP_HOME/release && git_main)
error_trap 'pull warp release'


if [ "$BUILD_RESET" ]; then
    (cd $BUILD_HOME && rm -rf connect)
    (cd $BUILD_HOME && rm -rf operator-core)
    (cd $BUILD_HOME && rm -rf sidecar)
    (cd $BUILD_HOME && rm -rf gvisor)
    (cd $BUILD_HOME && rm -rf sdk)
    (cd $BUILD_HOME && rm -rf android)
    (cd $BUILD_HOME && rm -rf apple)
    (cd $BUILD_HOME && rm -rf windows)
    (cd $BUILD_HOME && rm -rf linux)
    (cd $BUILD_HOME && rm -rf sn)
    (cd $BUILD_HOME && rm -rf server)
    (cd $BUILD_HOME && rm -rf web)
    (cd $BUILD_HOME && rm -rf warp)
    (cd $BUILD_HOME && rm -rf glog)
    (cd $BUILD_HOME && rm -rf quic-go)
    (cd $BUILD_HOME && rm -rf proxy)
    (cd $BUILD_HOME && rm -rf userwireguard)
    (cd $BUILD_HOME && rm -rf goidenticons)
    (cd $BUILD_HOME && rm -rf extension)
    (cd $BUILD_HOME && rm -rf localizations)
    (cd $BUILD_HOME && rm -rf openwrt)
    (cd $BUILD_HOME && 
        git stash -u && 
        git reset --hard && 
        git submodule update --init)
    error_trap 'reset'
fi


BUILD_PRE_COMMIT=`cd $BUILD_HOME && git log -1 --format=%H`
# rebase-pull (not plain pull) for the build repo itself: a failed prior run
# can strand its machine-generated version-stamp commit on local main (the
# stamp push raced another push or the network), and a plain pull then fails
# on the divergence — every later run would fail here until someone
# intervened. Rebasing carries the stray stamp forward; the next successful
# stamp push includes it.
(cd $BUILD_HOME &&
    git diff --quiet && git diff --cached --quiet &&
    git checkout main &&
    git pull --rebase &&
    git submodule update --init --recursive)
error_trap 'pull'
remove_retired_submodule_checkouts "$BUILD_HOME"
error_trap 'remove retired submodule checkouts'
BUILD_COMMIT=`cd $BUILD_HOME && git log -1 --format=%H`
if [ "$BUILD_PRE_COMMIT" != "$BUILD_COMMIT" ]; then
    builder_message "Build repo updated. Must restart to use the latest script."
    exit 1
fi


ANDROID_NDK_VERSION=29.0.14206865
sdkmanager "ndk;$ANDROID_NDK_VERSION"
error_trap 'android ndk'
export ANDROID_NDK_HOME="$ANDROID_HOME/ndk/$ANDROID_NDK_VERSION"


(cd $BUILD_HOME/connect && git_main)
error_trap 'pull connect'
(cd $BUILD_HOME/operator-core && git_main)
error_trap 'pull operator-core'
(cd $BUILD_HOME/sidecar && git_main)
error_trap 'pull sidecar'
ur_release_preflight
error_trap 'ur: release preflight'
compute_policy_preflight
error_trap 'the signed list of providers: preflight'
# gVisor's Go-consumable source lives on the fork's go branch. Keep its
# module/import path gvisor.dev/gvisor; release consumers use an immutable
# fork revision, while local checkouts replace it with this sibling source.
(cd $BUILD_HOME/gvisor && git_main go)
error_trap 'pull gvisor go'
# The development modules replace gvisor.dev/gvisor with the sibling checkout.
# Published release modules cannot retain a local-path replace: resolve the
# exact checked-out fork commit to an immutable Go pseudo-version instead.
GVISOR_COMMIT=$(git -C "$BUILD_HOME/gvisor" rev-parse HEAD)
GVISOR_COMMIT_SHORT=$(git -C "$BUILD_HOME/gvisor" rev-parse --short=12 HEAD)
GVISOR_GO_VERSION=$(GOWORK=off GOPROXY=direct go list -m -f '{{.Version}}' "github.com/urnetwork/gvisor@$GVISOR_COMMIT")
error_trap 'query immutable gvisor go revision'
case "$GVISOR_GO_VERSION" in
    *-"$GVISOR_COMMIT_SHORT") ;;
    *) false ;;
esac
error_trap 'match immutable gvisor go revision'
test "$(head -n 1 "$BUILD_HOME/gvisor/go.mod")" = 'module gvisor.dev/gvisor'
error_trap 'verify gvisor module path'
(cd $BUILD_HOME/sdk && git_main)
error_trap 'pull sdk'
(cd $BUILD_HOME/android && git_main)
error_trap 'pull android'
(cd $BUILD_HOME/apple && git_main)
error_trap 'pull apple'
(cd $BUILD_HOME/windows && git_main)
error_trap 'pull windows'
(cd $BUILD_HOME/linux && git_main)
error_trap 'pull linux'
(cd $BUILD_HOME/openwrt && git_main)
error_trap 'pull openwrt'
(cd $BUILD_HOME/sn && git_main)
error_trap 'pull sn'
(cd $BUILD_HOME/server && git_main)
error_trap 'pull server'
(cd $BUILD_HOME/web && git_main)
error_trap 'pull web'
(cd $BUILD_HOME/warp && git_main)
error_trap 'pull warp'
(cd $BUILD_HOME/glog && git_main master)
error_trap 'pull glog'
(cd $BUILD_HOME/quic-go && git_main)
error_trap 'pull quic-go'
(cd $BUILD_HOME/proxy && git_main)
error_trap 'pull proxy'
(cd $BUILD_HOME/userwireguard && git_main master)
error_trap 'pull userwireguard'
(cd $BUILD_HOME/goidenticons && git_main)
error_trap 'pull goidenticons'
(cd $BUILD_HOME/extension && git_main)
error_trap 'pull extension'
(cd $BUILD_HOME/localizations && git_main)
error_trap 'pull localizations'
(cd $WARP_HOME/mmm && git_main)
error_trap 'pull mmm'

# The scheduled IP-database-only run (ip-databases.zsh) stops here, with every
# checkout on main and before any version, draft or checkpoint journal.
if [[ "${BUILD_IP_DATABASES_ONLY:-}" = 1 ]]; then
    ip_databases_only
    error_trap 'IP-database-only refresh'
    exit 0
fi
# So does the run that only makes a skill pack (skill-pack.zsh).
if [[ "${BUILD_SKILL_PACK_ONLY:-}" = 1 ]]; then
    skill_pack_only
    error_trap 'skill-pack-only run'
    exit 0
fi

go_apps_preflight
error_trap 'the parts of Go apps'

# sdk server route pin drift (owner 2026-12-21: a drift report goes to Slack,
# and no suite fails). The sdk's route tests compare the sdk with the server's
# route table at the commit sdk testdata/server-route-pin.txt pins, never with a
# server checkout, so nothing fails when server main moves past the pin (sdk
# AUTHZ-CLIENT.md, "The server route pin"). sdk tools/serverroutepin check reads
# server api/route_authz.go at the server checkout's HEAD with git show and
# compares it with the pin. It exits 0 in step: nothing is posted, and its line
# is in the build log. It exits 1 when the server differs: the report is
# posted, trimmed for Slack, with the count of each kind of difference and of
# those the sdk decides first, which the report lists first. Any other exit
# (2) means it cannot tell, and that is posted with why. go run turns every
# failure into exit 1, so the tool is built first, and a build that fails is
# posted as cannot tell. The step runs here, right after the pulls, when the
# sdk and server checkouts are on the main commits this release cuts its
# version branches from, and before any step that can stop the release, so the
# report goes out on a night the release fails too. The IP-database-only run
# has exited above, and a resumed release skips this block, so neither posts
# it. The step never stops the release and leaves no failed status behind.
#
# sdk_route_pin_block: the text as a Slack code block of at most 2400
# characters (a section's text is at most 3000), its backslashes doubled for
# builder_message's echo.
sdk_route_pin_block () {
    local text="$1"
    if (( ${#text} > 2400 )); then
        text="${text[1,2400]}"$'\n'"... cut here; the whole output is in the build log"
    fi
    print -rn -- "\`\`\`\n${text//\\/\\\\}\n\`\`\`"
}
report_sdk_route_pin_drift () {
    local cannot_tell="sdk server route pin: could not tell whether server main has moved past the sdk's pin"
    local work output line decide=0
    local -a lines kept
    integer code i differences=0 added=0 removed=0 reclassified=0
    work=$(mktemp -d "${TMPDIR:-/tmp}/sdk-route-pin.XXXXXXXX")
    if [[ $? != 0 || -z "$work" ]]; then
        builder_message "$cannot_tell (no temporary directory for the check). Nothing fails."
        return 0
    fi
    # GOFLAGS empty: a builder -mod=mod would rewrite the sdk's go.sum
    output=$(cd "$BUILD_HOME/sdk" && GOWORK=off GOFLAGS= go build -o "$work/serverroutepin" ./tools/serverroutepin 2>&1)
    code=$?
    if (( code != 0 )); then
        rm -rf -- "$work"
        print -r -- "$output"
        lines=("${(@f)output}")
        builder_message "$cannot_tell (the check did not build, go build exit $code). Nothing fails. Why:\n$(sdk_route_pin_block "${(F)lines[1,12]}")"
        return 0
    fi
    output=$(cd "$BUILD_HOME/sdk" && "$work/serverroutepin" -server "$BUILD_HOME/server" check HEAD 2>&1)
    code=$?
    rm -rf -- "$work"
    print -r -- "$output"
    lines=("${(@f)output}")
    case $code in
        (0) ;;
        (1)
            # the report's first 20 differences, the ones the sdk decides first,
            # between its first line and its last (what to do)
            for (( i = 1; i <= ${#lines}; i++ )); do
                line=$lines[i]
                if [[ "$line" == '  '[-+~]' '* ]]; then
                    (( differences += 1 ))
                    case $line[3] in
                        (+) (( added += 1 )) ;;
                        (-) (( removed += 1 )) ;;
                        (*) (( reclassified += 1 )) ;;
                    esac
                    if (( differences <= 20 || i == ${#lines} )); then kept+=("$line"); fi
                else
                    if [[ "$line" == <->' the sdk decides '* ]]; then decide=${line%% *}; fi
                    if (( i == ${#lines} && differences > 20 )); then
                        kept+=("  ... and $(( differences - 20 )) more, in the build log")
                    fi
                    if (( differences < 20 || i == ${#lines} )); then kept+=("$line"); fi
                fi
            done
            builder_message "sdk server route pin: server main has moved past the sdk's pin. Differences: $differences ($added added, $removed removed, $reclassified reclassified), $decide of them for the sdk to decide first. Nothing fails: the sdk's route tests read only the pin. Move the pin in an sdk commit (sdk AUTHZ-CLIENT.md, \"The server route pin\").\n$(sdk_route_pin_block "${(F)kept}")"
            ;;
        (*)
            builder_message "$cannot_tell (check exit $code). Nothing fails. Why:\n$(sdk_route_pin_block "${(F)lines[1,12]}")"
            ;;
    esac
    return 0
}
report_sdk_route_pin_drift

# Read pins from the selected component recipes, including the manager service,
# before generators, candidates, version allocation or any image publication.
python3 -B "$BUILD_HOME/all/check-node-versions.py" "$BUILD_HOME" "$WARP_HOME/mmm"
error_trap 'component Node versions before preparation'

# Warm the byte-verified package cache before long artifact builds. Each image
# stages and rechecks these same locked bytes again before invoking BuildKit.
python3 -B "$BUILD_HOME/server/cli/prepare-runtime-packages.py" --all
error_trap 'locked service runtime payloads before preparation'

# Check the provisioning receipt against the freshly selected SDK/toolchain
# contract before generators, candidate builds, version allocation or uploads.
bash "$BUILD_HOME/all/windows/preflight.sh"
error_trap 'Windows image readiness before preparation'

# refresh the generated connect IP tables from their live sources:
# security/main.go -> ip_security_cfaa_block.go (threat feeds) and
# ip_security_messaging_meta.go (Meta's AS32934 prefixes for the WhatsApp
# exception, from RADb over whois, TCP 43), blocker/main.go -> ip_blocker_block.go.
# Runs while every repo is still on main so the tests below exercise the update.
# The commit + push to connect main happens after the release version is staged
# (the commit message carries it) and before the version branches are cut — see
# the matching CONNECT_IP_UPDATE block below.
if [ "$CONNECT_IP_UPDATE" ]; then
    builder_message "updating the generated connect ip tables (security + blocker)"
    (cd $BUILD_HOME/connect &&
        go run ./security &&
        go run ./blocker)
    error_trap 'connect ip update'
fi

# ur.io's browser module is compiled from the checkouts beside mmm: the sdk, and
# connect, quic-go and whatever else sdk/js/go.mod replaces with a directory.
# builder/build.sh pulled those shortly before this run pulled its own, and the
# tables above were generated in this run's connect only. So that the site ships
# the code of the release, a checkout that a push between the two pulls left at
# another commit goes to this run's, and it gets what this run generated, as a
# commit on no branch. Its tree stays clean: the seal and a resume, which skips
# this step, see one fixed source, and the next run's checkout of main leaves the
# commit behind, with nothing to stash. Only changes of its own, which must not be
# lost, or a commit it cannot get stop the release, here, before anything is built.
# mmm's sync-sdk.mjs compares the sources by content, so it builds the module
# again for new ones.
give_site_module_release_sources () {
    local replaced target name site release site_commit release_commit own_changes site_diff release_diff
    local -a names
    local -a exact_diff=(diff --no-ext-diff --no-textconv --binary --full-index)
    # the release's go.mod: the one beside mmm can be older
    replaced=$(cd "$BUILD_HOME/sdk/js" && go mod edit -json |
        jq -er '.Replace[] | select(.New.Version == null) | .New.Path') || return $?
    for target in "${(@f)replaced}"; do
        target="$BUILD_HOME/sdk/js/$target"
        target="${${target:a}#${BUILD_HOME:a}/}"
        names+=("${target%%/*}")
    done
    for name in "${(@u)names}"; do
        site="$WARP_HOME/$name" release="$BUILD_HOME/$name"
        if [[ ! -e "$site/.git" ]]; then
            builder_message "error: ur.io's browser module is compiled from $site, and there is no checkout. xops/builder/build.sh has to pull it."
            return 1
        fi
        release_commit=$(git -C "$release" rev-parse HEAD) || return $?
        site_commit=$(git -C "$site" rev-parse HEAD) || return $?
        own_changes=$(git -C "$site" status --porcelain) || return $?
        if [[ -n "$own_changes" ]]; then
            builder_message "error: ur.io's browser module is compiled from $site, which has changes of its own. Keep or remove them, then start the release again."
            return 1
        fi
        if [[ "$site_commit" != "$release_commit" ]]; then
            # from the release's checkout, which can hold a commit main never got
            git -C "$site" fetch --quiet --no-tags "$release" HEAD &&
                git -C "$site" checkout --quiet --detach "$release_commit" || {
                builder_message "error: $site, which ur.io's browser module is compiled from, could not be brought to the release's commit ${release_commit:0:9}. The build log has the reason."
                return 1
            }
            print -r -- "ur.io's browser module: $name beside mmm went from ${site_commit:0:9} to the release's commit ${release_commit:0:9}"
        fi
        if ! git -C "$release" diff --quiet HEAD; then
            git -C "$release" $exact_diff HEAD | git -C "$site" apply --index &&
                git -C "$site" checkout --quiet --detach &&
                git -C "$site" commit --quiet -m "generated by a release, for ur.io's browser module; on no branch" ||
                return $?
        fi
        own_changes=$(git -C "$site" status --porcelain) || return $?
        site_diff=$(git -C "$site" $exact_diff "$release_commit" HEAD) || return $?
        release_diff=$(git -C "$release" $exact_diff HEAD) || return $?
        if [[ -n "$own_changes" || "$site_diff" != "$release_diff" ]]; then
            builder_message "error: $site, which ur.io's browser module is compiled from, still differs from the release's $name."
            return 1
        fi
    done
}
give_site_module_release_sources
error_trap "the release's sources for ur.io's browser module"

# Consume the committed ur.io changelog and desktop download metadata.
# Their standalone generators query GitHub and belong to separate maintenance;
# a release build must not spend API requests refreshing these inputs.
builder_message "using committed ur.io changelog and desktop release metadata"

# The site must not ship a /changelog older than the desktop release it
# advertises: the gate fails when LATEST_VERSION trails the newest stable
# platform release in DESKTOP_RELEASE (skipped while there is none) or the
# newest entry is more than 14 days behind it (ALLOW_STALE_CHANGELOG=1 overrides).
(cd $WARP_HOME/mmm/ur.io && node react/scripts/check-changelog-fresh.mjs)
error_trap 'ur.io changelog freshness'

# The per-URL content-date record (sitemap lastmod + dateModified) is derived
# from the docs, country data and API spec and committed with them; regenerate
# it here so the release commit below carries the record its build checks.
# The page dates (react/src/data/page-dates.js) come from the git history of
# each page's sources. The web build's prebuild regenerates them too, so a
# stale committed module would leave this checkout dirty after the build and
# block the next release's pull; regenerate and commit them here as well.
(cd $WARP_HOME/mmm/ur.io &&
    node react/scripts/generate-docs.mjs &&
    node react/scripts/content-dates.mjs &&
    node react/scripts/generate-page-dates.mjs)
error_trap 'ur.io content dates update'

# regenerate every app's strings from the shared localization store:
# localizations/keys/*.yaml -> android res/values*, apple Localizable.xcstrings,
# windows .resw, linux .po. Runs while every repo is still on main (localizations
# included, pulled above) so the tests below exercise the freshly generated
# strings. Unlike the connect IP tables this is not flag-gated — the store is the
# single source of truth, so the generated files must match it on every build.
# The codegen is byte-stable, so an unchanged store produces no commit below.
# The commit + push to each app repo happens after the release version is staged
# (the commit message carries it) and before the version branches are cut — see
# the matching localizations block below.
builder_message "generating app localizations from the shared store"
(cd $BUILD_HOME/localizations &&
    npm ci --silent &&
    URNETWORK_ROOT="$BUILD_HOME" npm run gen)
error_trap 'localizations codegen'

# scan every app string the shared store generated for the production compute
# policy's staging-only identifiers (sidecar DESIGN-COMPUTE §5.4's codenames,
# D-TEEP-7: each release's strings are scanned). The scanner checks each
# generated file against the store's own output, then hands each string to
# server's sidecarctl compute policy scan-corpus, which holds it to the
# operator's registry (UR_COMPUTE_POLICY_PRODUCTION_DENY_FILE) as production
# policy signing does. The supervisor holds every process the scan starts until
# none is left. No registry, a match or a scan it cannot finish fails the
# release; the messages never repeat a string, an entry or the registry's path.
# The production compute policy's release copy, which the sidecar binaries
# embed (sidecar attest_policy_release/), is scanned the same way where the
# release carries one: its disclosures in every locale, provider names and model
# names. So is every string ur can print but what reaches it at run time, its
# help, usages, listing labels and errors: the string literals and embedded files
# of each sidecar package go list says a release build of ur or ur-engine
# compiles, for each target sidecar/cli's Makefile builds. The matcher is built
# from this release's server and sidecar (server's go.mod replaces sidecar with
# ../sidecar) before the module paths take their version, and removed whether or
# not the scan passes.
release_disclosure_scan () {
    local matcher_dir scan_result
    local policy_copy="$BUILD_HOME/sidecar/attest_policy_release/compute-policy.json"
    matcher_dir=$(mktemp -d "${TMPDIR:-/tmp}/release-disclosure-matcher.XXXXXXXX") || return $?
    (cd "$BUILD_HOME/server/sidecarctl" &&
        GOWORK=off GOFLAGS= CGO_ENABLED=0 go build -trimpath -o "$matcher_dir/sidecarctl" .) &&
        python3 "$BUILD_HOME/all/release-disclosure-supervisor.py" scan --native-localizations \
            "$BUILD_HOME" "$matcher_dir/sidecarctl" "$(command -v node)" < /dev/null &&
        { [[ ! -e "$policy_copy" && ! -L "$policy_copy" ]] ||
            python3 "$BUILD_HOME/all/release-disclosure-supervisor.py" scan-file json \
                "$policy_copy" "$matcher_dir/sidecarctl" < /dev/null; } &&
        python3 "$BUILD_HOME/all/release-disclosure-supervisor.py" scan --ur-sources \
            "$BUILD_HOME/sidecar" "$matcher_dir/sidecarctl" "$(command -v go)" < /dev/null
    scan_result=$?
    rm -rf -- "$matcher_dir"
    return $scan_result
}
compute_policy_check
error_trap 'the signed list of providers: check'

builder_message "scanning app localizations and ur's strings for staging-only identifiers"
release_disclosure_scan
error_trap 'release disclosure scan of app localizations and ur'

# Render every onboarding template/locale against this run's selected store
# before allocating a version or making production changes. The later Brevo
# export uses the same root; a stale standalone store must not be selected.
(cd "$WARP_HOME/mmm/onboarding" &&
    npm ci --silent &&
    URNETWORK_ROOT="$BUILD_HOME" node build.mjs check)
error_trap 'onboarding email templates before release preparation'
if [ -f "$WARP_HOME/config/main/reengagement.yml" ]; then
    (cd "$WARP_HOME/mmm/reengagement" && URNETWORK_ROOT="$BUILD_HOME" node build.mjs check)
    error_trap 're-engagement email templates before release preparation'
fi
python3 -B "$BUILD_HOME/all/release-state.py" check-brevo-contract "$WARP_HOME"
error_trap 'Brevo generator state contracts before release preparation'

# These dependency-free Linux regressions must fail before allocating a release
# or publishing expensive SDK/desktop artifacts, even when BUILD_TEST is empty.
python3 -B "$BUILD_HOME/linux/app/tests/Preflight.py"
error_trap 'linux auth/session and UI preflight'

# The sdk's generated files and mobile API, before anything expensive. A number
# field with an alias type stops a release hours later, at the Android library.
# Files older than their source can stop it at a desktop app, or cost the release
# its Python, Java, C#, Rust and Ruby packages. Three short checks of the sdk
# checkout find both here:
#   the C interface (cgo) is what its generator writes from the sdk
#   the package bindings are what theirs writes from the C header
#   the mobile API has no declaration that gobind turns into code that does not
#   compile
# All three report before a failure stops the release, and each message names the
# files or declarations and the repair. Stale bindings are a warning, like a
# stable package that fails: their packages can be made later from this nightly.
# A test that reports no pass has not run, and fails too. GOFLAGS empty: a builder
# -mod=mod would rewrite the sdk's go.sum.
# -count=1: the tests read files that Go's test cache does not know.
# -timeout 30m is for a hang: with an empty Go cache the C interface test compiles
# the sdk and all its modules within its own time.
sdk_source_failed=()
sdk_source_passed=()
sdk_source_check () {
    local level="$1" name="$2" pass_line="$3" reason="$4" repair="$5" output lines
    integer code start=$SECONDS
    shift 5
    output=$(cd "$BUILD_HOME/sdk" && GOWORK=off GOFLAGS= go "$@" 2>&1)
    code=$?
    print -r -- "$output"
    if [[ $code == 0 && "$output" == *"$pass_line"* ]]; then
        sdk_source_passed+=("$name $(( SECONDS - start ))s")
        return 0
    fi
    if [[ "$level" == error ]]; then
        sdk_source_failed+=("$name")
    fi
    lines=$(grep -m 10 -E "$reason" <<< "$output")
    if [[ -n "$lines" ]]; then
        builder_message "$level: sdk $name: $repair\n$lines"
    else
        builder_message "$level: sdk $name: the check failed or did not run (exit $code); see the build log"
    fi
}
sdk_source_check error 'C interface' '--- PASS: TestGeneratedArtifactsMatchCurrentSDKSurface' ' is stale: |omitted manual export' \
    'older than the sdk. In the sdk run `make -C cgo generate`, then `go -C packaging run . generate`, and commit both.' \
    -C cgo test -count=1 -timeout 30m -v -run '^TestGeneratedArtifactsMatchCurrentSDKSurface$' ./gen
sdk_source_check warning 'package bindings' '' 'generated bindings stale or unreadable: ' \
    'older than the C header. The build goes on without this release'"'"'s Python, Java, C#, Rust and Ruby packages. In the sdk run `go -C packaging run . generate` and commit the files.' \
    -C packaging run . check-generated
# The mobile API test loads the sdk without the network, so bring the modules of
# its three views first. If one cannot be fetched, the test says so.
for sdk_mobile_view in 'android sdk_mobile_bind' 'ios sdk_mobile_bind' 'ios sdk_mobile_bind,ios_extension'; do
    (cd "$BUILD_HOME/sdk" &&
        GOWORK=off GOFLAGS= GOOS=${sdk_mobile_view% *} GOARCH=arm64 CGO_ENABLED=0 \
            go -C build list -deps -tags "${sdk_mobile_view#* }" github.com/urnetwork/sdk > /dev/null)
done
sdk_source_check error 'mobile API' '--- PASS: TestMobileApiAvoidsAliasesGobindMishandles' ' (has|uses) alias type ' \
    'gobind does not handle an alias type here. Declare the basic type in the sdk instead.' \
    -C build test -count=1 -timeout 30m -v -run '^TestMobileApiAvoidsAliasesGobindMishandles$' ./cmd/mobileexports
(( ${#sdk_source_failed} == 0 ))
error_trap "sdk source checks: ${(j:, :)sdk_source_failed}"
builder_message "sdk source checks passed: ${(j:, :)sdk_source_passed}"

# Gradle and deployment guard planning both need the freshly selected Warpctl.
# Compile this before candidate sites so existing infrastructure blockers fail
# before the expensive work. No release version is allocated by this check.
python3 "$BUILD_HOME/all/release-state.py" check-inputs "$WARP_HOME"
error_trap 'check supported sealed compiler inputs'
(cd $BUILD_HOME/warp/warpctl && make)
error_trap 'build bootstrap warpctl'
timeout --kill-after=10 300 bash "$BUILD_HOME/all/check-bootstrap-go.sh"
error_trap 'bootstrap Go binary security checks'
export PATH="$BUILD_HOME/warp/warpctl/build/darwin/arm64:$PATH"
if [[ ! `which warpctl` = "$BUILD_HOME/warp/warpctl/build/darwin/arm64/warpctl" ]]; then
    builder_message "Build warpctl is not first on the PATH ($(which warpctl))."
    exit 1
fi
RELEASE_DOCKER_NAMESPACE=$(warpctl ls docker-namespace)
error_trap 'resolve early release registry namespace'
[[ "$RELEASE_DOCKER_NAMESPACE" = bringyour ]]
error_trap 'production release requires bringyour registry namespace'
release_early_preflight "$BUILD_HOME/server/bringyourctl" future
error_trap 'early read-only deployment preflight'

# ur.io serves the toolchain of Go apps and names its hash in its code, so it is there before the site's first build.
builder_message "building the toolchain of Go apps"
go_apps_build
error_trap 'the toolchain of Go apps'
(cd "$WARP_HOME/mmm/ur.io/react" && node scripts/stage-go-toolchain.mjs "$UR_GO_APPS_DIR/go-apps")
error_trap 'ur.io: the toolchain of Go apps'

# Build both sites with their complete check batteries before any app or
# service release work: ur.xyz through web, and ur.io through the mmm service
# (mmm/mmm, the nginx front for the sites whose source lives in mmm). The final
# web and mmm builds regenerate release artifacts but do not repeat these
# checks. Bind each site's locale generator to this run's localization
# checkout, including when mmm lives outside BUILD_HOME.
# ur.xyz's page dates (sitemap lastmod) are written by its build and committed
# with the content they date: its checks refuse a record that is not. A push of
# page text alone leaves the record behind, so write and commit it here. The
# checks have not run yet, so the commit stays off main until it is pushed below.
builder_message "updating ur.xyz page dates"
(cd "$BUILD_HOME/web/web" && URNETWORK_ROOT="$BUILD_HOME" make build-preview WEB_BUILD_CHECKS=0)
error_trap 'ur.xyz page dates update'
WEB_SOURCE_HEAD=$(git -C "$BUILD_HOME/web" rev-parse HEAD)
error_trap 'select web candidate source'
(cd "$BUILD_HOME/web" &&
    git add -- ur.xyz/astro/page-dates.json ur.xyz/astro/page-dates &&
    if ! git diff --cached --quiet; then
        git checkout --quiet --detach &&
            git commit --quiet -m 'ur.xyz page dates update'
    fi)
error_trap 'ur.xyz page dates commit'
builder_message "checking web builds after localization updates"
(cd "$BUILD_HOME/web/web" && URNETWORK_ROOT="$BUILD_HOME" make check)
error_trap 'web build checks'
WEB_CANDIDATE_RECEIPT=$(python3 "$BUILD_HOME/all/release-state.py" candidate "$WARP_HOME" web "$BUILD_HOME/web/web/build/preview.ur.xyz")
error_trap 'retain web candidate gate evidence'
builder_message "checking mmm builds after localization updates"
MMM_CANDIDATE_HEAD=$(git -C "$WARP_HOME/mmm" rev-parse HEAD)
error_trap 'select mmm candidate source'
(cd "$WARP_HOME/mmm/mmm" && URNETWORK_ROOT="$BUILD_HOME" make check)
error_trap 'mmm build checks'
MMM_CANDIDATE_RECEIPT=$(python3 "$BUILD_HOME/all/release-state.py" candidate "$WARP_HOME" mmm "$WARP_HOME/mmm/mmm/build/preview.ur.io" "$WARP_HOME/mmm/mmm/build/lag.dev" "$WARP_HOME/mmm/mmm/build/ww.dev")
error_trap 'retain mmm candidate gate evidence'

# license list gate: sdk/license.yml is embedded in the SDK and shown under
# Account -> Settings -> Licenses in every app, so it must list every dependency
# each app ships. -check recollects each app's dependencies offline (gradle
# runtime classpaths, Package.resolved, the npm lockfiles, the SDK's Go modules)
# from the sibling checkouts and fails on anything missing or stale. The fix is
# `go run ./licenses` in the sdk repo and a commit of license.yml. The site
# checkout lives under WARP_HOME, outside the build repository's siblings.
# ur's own list, which `ur licenses` prints, is sidecar/cli/licenses.json.gz: its
# fix is `go run ./licenses -ur` in the sdk repo and a commit in sidecar.
builder_message "checking the license lists against the dependencies of every app and of ur"
(cd $BUILD_HOME/sdk &&
    for target in sdk android apple web extension ur; do
        go run ./licenses -check "$target" -mmm-dir "$WARP_HOME/mmm" || exit $?
    done)
error_trap 'license list check'

# android binding state gate: Compose state and state flows keep the value they
# hold when the next one is equal, and the sdk binding's equals is blind to a
# list and to a type with no exported field, so such a holder keeps drawing the
# value before. The sdk's tools/androidstatescan fails on a holder of such a
# value that android's binding-state-allowed.txt does not name with its reason,
# and on an entry no holder needs any more. android's build.sh runs the same
# check; this script builds android with gradle directly, so it runs here, with
# the other checks of the apps, before the sdk's module fork moves the tool under
# sdk/v<N>. It reads only Kotlin sources, which nothing after the pull changes.
builder_message "checking android's state against the sdk binding's equals"
(cd $BUILD_HOME/sdk &&
    go run ./tools/androidstatescan "$BUILD_HOME/android/app/app/src" "$BUILD_HOME/android/binding-state-allowed.txt")
error_trap 'android binding state scan'

# local routes copy gate: the sdk keeps one list of the destinations the tunnel
# never captures (sdk tunnel_local_routes.go), and each app keeps a copy of it,
# or of its complement, which must be the sdk's list in the sdk's order:
# android's Always-on guard, which runs before first unlock, where the sdk
# cannot load; windows' and linux's compiled route tables and firewall permits;
# apple's route test fixtures. The sdk's tools/localroutescopy fails on a copy
# that differs, naming it. Each app's build.sh runs the same check; this script
# builds the apps without those scripts (gradle, xcodebuild, all/build-windows.sh,
# all/build-linux.sh), so it runs here for every app, with the other checks of
# the apps, before the sdk's module fork moves the tool under sdk/v<N>. Every app
# is checked before a difference stops the release. It reads only the copies'
# sources, which nothing after the pull changes.
builder_message "checking every app's copy of the sdk's local destinations"
local_routes_copy_failed=()
for local_routes_app in android apple windows linux; do
    go -C "$BUILD_HOME/sdk" run ./tools/localroutescopy "$local_routes_app" "$BUILD_HOME/$local_routes_app" ||
        local_routes_copy_failed+=("$local_routes_app")
done
(( ${#local_routes_copy_failed} == 0 ))
error_trap "local routes copy check: ${(j:, :)local_routes_copy_failed}"

# Dependency vulnerability gate. osv-scanner reports what the OSV database knows
# about every module in the dependency graph; this fails the build on CRITICAL or
# HIGH findings and reports the rest.
#
# Severity resolution is deliberate, not incidental: the Go vulnerability database
# (GO-* records) carries NO severity field, so the scanner's own max_severity is
# empty for pure-Go findings and a naive "fail if any vulnerability" gate would
# block every build on known-LOW advisories. Each finding's GHSA alias does carry
# a rating, so severities come from the OSV API by alias. A finding whose severity
# cannot be resolved is reported and does NOT fail the build — an unknown rating is
# not evidence of a high one, and a network hiccup must not become a release veto.
# Set BUILD_SKIP_VULN_SCAN to skip (intended for offline/dev runs only).
scan_vulnerabilities () {
    scan_dir="$1"
    scan_out="$BUILD_HOME/.osv-$scan_dir.json"

    # rc 1 means "vulnerabilities found", which is not a scanner failure; any
    # other non-zero rc is (bad flags, unreadable tree, network down)
    osv-scanner scan source -r "$BUILD_HOME/$scan_dir" \
        --data-source native \
        --format json \
        --output-file "$scan_out" >/dev/null 2>&1
    scan_code=$?
    if [ $scan_code != 0 ] && [ $scan_code != 1 ]; then
        builder_message "error($scan_code): osv-scanner failed to scan $scan_dir"
        exit $scan_code
    fi

    # id<TAB>package<TAB>aliases, one line per finding
    findings=$(jq -r '
        .results[]?.packages[]? |
        .package.name as $pkg |
        .vulnerabilities[]? |
        [.id, $pkg, ((.aliases // []) | join(","))] | @tsv
    ' "$scan_out" 2>/dev/null | sort -u)

    if [ -z "$findings" ]; then
        builder_message "$scan_dir: no known dependency vulnerabilities."
        return 0
    fi

    # the resolved severities are accumulated in a file: the read loop below
    # runs in a subshell under a pipe, so variables set inside it would not
    # survive to the checks after it
    severities_file="$BUILD_HOME/.osv-$scan_dir.severities"
    rm -f "$severities_file"
    echo "$findings" | while IFS=$'\t' read -r vuln_id pkg vuln_aliases; do
        severity=""
        # the finding's own id first (npm/other ecosystems report GHSA ids
        # directly and those records carry the rating), then its aliases (a
        # GO-* record has no severity of its own but aliases a GHSA that does)
        for lookup_id in "$vuln_id" ${(s:,:)vuln_aliases}; do
            case "$lookup_id" in
                GHSA-*)
                    severity=$(curl -s --max-time 20 "https://api.osv.dev/v1/vulns/$lookup_id" |
                        jq -r '.database_specific.severity // empty' 2>/dev/null)
                    ;;
            esac
            if [ "$severity" ]; then
                break
            fi
        done
        if [ -z "$severity" ]; then
            severity="UNKNOWN"
        fi
        echo "$severity\t$vuln_id\t$pkg" >> "$severities_file"
    done

    blocking=$(grep -E '^(CRITICAL|HIGH)\t' "$severities_file" 2>/dev/null)
    reported=$(sort "$severities_file" 2>/dev/null)
    rm -f "$severities_file"

    builder_message "$scan_dir dependency vulnerabilities:\n$reported"

    if [ "$blocking" ]; then
        builder_message "error: $scan_dir has critical/high dependency vulnerabilities:\n$blocking"
        exit 1
    fi
    builder_message "$scan_dir: no critical or high dependency vulnerabilities."
}

if [ ! "$BUILD_SKIP_VULN_SCAN" ]; then
    builder_message "scanning dependencies for known vulnerabilities"
    if ! which osv-scanner > /dev/null; then
        builder_message "installing osv-scanner"
        go install github.com/google/osv-scanner/v2/cmd/osv-scanner@latest
        error_trap 'install osv-scanner'
        export PATH="$(go env GOPATH)/bin:$PATH"
    fi
    # osv-scanner reads every go.mod and lockfile under each checkout named
    # here. URnetwork's quic-go is a checkout of its own: its go.mod is no
    # longer inside the server's tree.
    for scan_dir in warp sdk server quic-go operator-core sidecar; do
        scan_vulnerabilities "$scan_dir"
    done
    builder_message "dependency vulnerability scan passed."
fi

# The tests of the programs that build, check and publish the SDK packages, on
# every nightly, BUILD_TEST or not: a fault there otherwise shows up hours later,
# in a package stage. They use fake registries and see no publishing credential.
# A failure is a warning: these tests ran only on developers' machines so far,
# and a stable package that fails does not stop the release either.
builder_message "testing the SDK package programs"
if ! sdk_program_tests=$(unset NPM_TOKEN NODE_AUTH_TOKEN TWINE_PASSWORD PYPI_TOKEN NUGET_API_KEY GEM_HOST_API_KEY \
    CARGO_REGISTRY_TOKEN MAVEN_CENTRAL_USERNAME MAVEN_CENTRAL_PASSWORD SDK_GPG_KEY_ID \
    SDK_SWIFT_GIT_TOKEN CONAN_LOGIN_USERNAME CONAN_PASSWORD SDK_VCPKG_GIT_TOKEN \
    SDK_PACKAGE_VERSION SDK_PACKAGE_CHANNEL WARP_VERSION EXTERNAL_WARP_VERSION
    go -C "$BUILD_HOME/sdk/packaging" test -count=1 -v -timeout 10m . 2>&1); then
    print -r -- "$sdk_program_tests"
    sdk_program_failures=$(print -r -- "$sdk_program_tests" | sed -n 's/^--- FAIL: \([^ ]*\).*/\1/p' | head -10 | paste -sd ' ' -)
    builder_message "WARNING: the tests of the SDK package programs failed (${sdk_program_failures:-they did not run to the end}). The build goes on; the SDK packages of this nightly need a look before they are published. The full output is in the build log."
fi
# A test that needs a tool this machine doesn't have skips itself and says why.
# Name each, so that a green step doesn't look as if it had run.
print -r -- "$sdk_program_tests" | awk '
    /^=== RUN/ { why = "no reason given" }
    /^ +[^ ]+_test\.go:[0-9]+: / { why = $0; sub(/^ +[^ ]+ /, "", why) }
    /^--- SKIP: / { print "SDK package test not run: " $3 " (" why ")" }'

# Cross-platform build guards (owner 2026-12-21). A native run type-checks only
# the host's files, so a test or file in connect, sdk or server that reaches a
# symbol another platform lacks (syscall.Dup2 on linux/arm64, a macOS-only
# constant) breaks that platform's suite or build while every run on this Mac
# passes. In each repository, TestPlatformTestPackagesCompile
# (internal/platformtargets) with URNETWORK_TEST_PLATFORM_TARGETS=1 runs go vet
# -buildtag in every module the repository tracks for linux and macOS on both
# architectures and android/arm64 (sdk adds the gomobile builds' tag sets) and
# logs one line per target, which this step reports. The repositories' suites
# leave the guard off. It runs on
# every nightly, BUILD_TEST or not, against the checkouts pulled above, and all
# three repositories report before a failure stops the release. -count=1: go
# vet reads packages the test binary does not, so a cached pass could hide a
# break. A guard that reports no target has not run, and fails too.
builder_message "vetting connect, sdk and server for every platform target"
platform_targets_failed=()
for platform_targets_repo in connect sdk server; do
    platform_targets_output=$(cd "$BUILD_HOME/$platform_targets_repo" &&
        URNETWORK_TEST_PLATFORM_TARGETS=1 go test -count=1 -timeout 0 -v \
            -run '^TestPlatformTestPackagesCompile$' ./internal/platformtargets 2>&1)
    platform_targets_status=$?
    print -r -- "$platform_targets_output"
    platform_targets_report=$(print -r -- "$platform_targets_output" | grep -o 'platform target .*')
    if [[ $platform_targets_status != 0 || -z "$platform_targets_report" ]]; then
        platform_targets_failed+=("$platform_targets_repo")
        builder_message "error: $platform_targets_repo does not build for every platform target (exit $platform_targets_status):\n${platform_targets_report:-no target reported; see the build log}"
    else
        builder_message "$platform_targets_repo builds for every platform target:\n$platform_targets_report"
    fi
done

# The guards cannot vet ios: an ios/arm64 binary links only with cgo, through
# Xcode's toolchain, which this Mac has (the Xcode check above). So connect's
# root module, and sdk's root module with each tag set the apple binding builds
# (sdk_mobile_bind for the app, sdk_mobile_bind,ios_extension for the packet
# tunnel extension; sdk/build/Makefile), are vetted with their tests, and the
# root package the binding wraps is built, for ios/arm64 with cgo on and Xcode's
# clang, with the
# flags gomobile gives the binding: the iphoneos SDK, arm64 and the binding's
# -iosversion 16.0. Commands are vetted, not linked: none ships on ios, and an
# ios executable links only through Xcode's external linker, so a command that
# cannot would stop the release for nothing. Each reports one line like the
# guards, and a failure stops the release with theirs.
builder_message "vetting and building connect and sdk for ios/arm64 with Xcode's clang"
ios_sdk_path=$(xcrun --sdk iphoneos --show-sdk-path) &&
    ios_clang=$(xcrun --sdk iphoneos --find clang)
if [[ $? != 0 || -z "$ios_sdk_path" || -z "$ios_clang" ]]; then
    platform_targets_failed+=("ios/arm64")
    builder_message "error: xcrun gives no iphoneos SDK or clang, so connect and sdk are not built for ios/arm64"
else
    ios_cflags="-isysroot $ios_sdk_path -miphoneos-version-min=16.0 -arch arm64"
    for ios_check in connect: sdk:sdk_mobile_bind sdk:sdk_mobile_bind,ios_extension; do
        ios_repo=${ios_check%%:*}
        ios_tags=${ios_check#*:}
        ios_target="ios/arm64${ios_tags:+ tags $ios_tags}"
        ios_tag_args=()
        if [[ -n "$ios_tags" ]]; then
            ios_tag_args=(-tags "$ios_tags")
        fi
        ios_start=$SECONDS
        ios_output=$({ cd "$BUILD_HOME/$ios_repo" &&
            export GOOS=ios GOARCH=arm64 CGO_ENABLED=1 CC="$ios_clang" CXX="$ios_clang++" \
                CGO_CFLAGS="$ios_cflags" CGO_CXXFLAGS="$ios_cflags" CGO_LDFLAGS="$ios_cflags" &&
            go vet "${ios_tag_args[@]}" ./... &&
            go build "${ios_tag_args[@]}" .; } 2>&1)
        ios_status=$?
        ios_elapsed=$(( SECONDS - ios_start ))
        print -r -- "$ios_output"
        if [[ $ios_status != 0 ]]; then
            platform_targets_failed+=("$ios_repo $ios_target")
            builder_message "error: $ios_repo does not build for $ios_target (exit $ios_status):\nplatform target $ios_target: failed in ${ios_elapsed}s; see the build log"
        else
            builder_message "$ios_repo builds for $ios_target:\nplatform target $ios_target: ok in ${ios_elapsed}s (vet and build)"
        fi
    done
fi
(( ${#platform_targets_failed} == 0 ))
error_trap "platform target guards: ${(j:, :)platform_targets_failed}"

if [ "$BUILD_TEST" ]; then
    builder_message "Build all test candidate"

    # Bring up the local test environment (postgres + redis on a dedicated
    # loopback IP) for the duration of the tests. server/local/run-local.sh blocks
    # in the foreground and restores /etc/hosts + tears down the containers on
    # exit, so we background it, wait for the DBs to go healthy, run the tests,
    # then stop it. NOTE: the build user needs passwordless sudo — run-local.sh
    # edits /etc/hosts and adds a loopback alias.
    builder_message "starting local test environment"
    "$BUILD_HOME/server/local/run-local.sh" &
    RUN_LOCAL_PID=$!
    stop_local_env () {
        if [ "$RUN_LOCAL_PID" ]; then
            # Kill run-local's blocking child (`compose logs -f`) so its own trap
            # runs the teardown (compose down + restore /etc/hosts + drop alias),
            # and TERM the script itself; then wait for the teardown to finish.
            pkill -TERM -P "$RUN_LOCAL_PID" 2>/dev/null
            kill -TERM "$RUN_LOCAL_PID" 2>/dev/null
            wait "$RUN_LOCAL_PID" 2>/dev/null
            RUN_LOCAL_PID=""
        fi
    }
    # Safety net: stop the env even if a test fails and error_trap exits the build.
    # (Setting EXIT replaces the apple identity cleanup trap, so chain it here.)
    trap 'stop_local_env; cleanup_apple_identity' EXIT

    # Wait for the containers run-local.sh starts to become healthy (names are
    # fixed in that script). Bail if run-local dies early.
    local_env_up=""
    for i in {1..180}; do
        kill -0 "$RUN_LOCAL_PID" 2>/dev/null || break
        pg_health=`docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{end}}' urnetwork-local-pg 2>/dev/null`
        redis_health=`docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{end}}' urnetwork-local-redis 2>/dev/null`
        if [ "$pg_health" = healthy ] && [ "$redis_health" = healthy ]; then
            local_env_up=1
            break
        fi
        sleep 1
    done
    if [ ! "$local_env_up" ]; then
        builder_message "error: local test environment did not come up"
        exit 1
    fi
    builder_message "local test environment ready"

    for m in `find $BUILD_HOME -type d -d 1 -exec basename {} \;`; do
        if [[ -e "$BUILD_HOME/$m/test.sh" ]]; then
            (cd $BUILD_HOME/$m && ./test.sh)
            error_trap "$m tests"
            builder_message "$m tests passed."
        fi
    done

    # SDK package variants live below the SDK checkout, so they are not found
    # by the top-level repository test loop above. Run every checked-in variant
    # entry point explicitly; each script performs its own native/package smoke
    # and exits non-zero on a load or consumer failure.
    sdk_test_platforms=(cgo js python ruby rust java kotlin swift csharp)
    for sdk_platform in "${sdk_test_platforms[@]}"; do
        sdk_test="$BUILD_HOME/sdk/$sdk_platform/test.sh"
        if [[ ! -x "$sdk_test" ]]; then
            builder_message "error: missing executable SDK test script: sdk/$sdk_platform/test.sh"
            exit 1
        fi
        (cd "$BUILD_HOME/sdk/$sdk_platform" && ./test.sh)
        error_trap "sdk/$sdk_platform tests"
        builder_message "sdk/$sdk_platform tests passed."
    done

    # The sidecar release on copies, then its size gates, while no version exists:
    # a broken rewrite stops here, before any tag does. The fixture needs this
    # checkout's real path, and make size needs Xcode, which this host has. Each
    # of the fixture's go tests names its own tests, so none runs twice (QD-1056):
    # the small planted runs take minutes and keep a tight hang guard, and the
    # real run, whose make check takes about an hour here and grows with the
    # tree, has room for that without letting a hang hold the release long.
    (cd "$BUILD_HOME/all" &&
        go test -count=1 -timeout 60m -tags sidecar_release_fixture -run '^TestFixture' .)
    error_trap 'sidecar release fixture planted runs'
    builder_message "sidecar release fixture planted runs passed."
    (cd "$BUILD_HOME/all" &&
        go test -count=1 -timeout 3h -tags sidecar_release_fixture -run '^TestSidecarReleaseFixture$' .)
    error_trap 'sidecar release fixture'
    builder_message "sidecar release fixture passed."
    (cd "$BUILD_HOME/sidecar" && make size)
    error_trap 'sidecar make size'
    builder_message "sidecar make size passed."

    # Tests done — stop the local environment and re-arm the apple identity
    # cleanup as the EXIT trap (a no-op when BUILD_APPLE_IDENTITY is unset).
    builder_message "stopping local test environment"
    stop_local_env
    trap cleanup_apple_identity EXIT

    builder_message "Build all test candidate passed. A version number can now be assigned."
fi


warpctl stage version next release --message="$HOST build all"
error_trap 'warpctl stage version'


# note on versions
# WARP_VERSION follows the format <version>+<version_code>
#              This is because the version can contain contain a pre-release tag,
#              and the version code is semantically the build tag.
# However, most systems choke on the "+" character.
# EXTERNAL_WARP_VERSION converts the "+<version_code>" to "-<version_code>"
#                       to deploy to external systems, git and docker container repo.
# Within the binaries we still use the "+".


WARP_VERSION_BASE=$(warpctl ls version)
error_trap 'warpctl version'
export WARP_VERSION_BASE
WARP_VERSION_CODE=$(warpctl ls version-code)
error_trap 'warpctl version code'
export WARP_VERSION_CODE
GO_MOD_VERSION=`echo $WARP_VERSION_BASE | $BUILD_SED 's/\([^\.]*\).*/\1/'`
if [ $GO_MOD_VERSION = 0 ] || [ $GO_MOD_VERSION = 1 ]; then
    GO_MOD_SUFFIX=''
else
    GO_MOD_SUFFIX="/v${GO_MOD_VERSION}"
fi
export WARP_VERSION="${WARP_VERSION_BASE}+${WARP_VERSION_CODE}"
export EXTERNAL_WARP_VERSION="${WARP_VERSION_BASE}-${WARP_VERSION_CODE}"
# Browser extension stores (Chrome Web Store and addons.mozilla.org) require a
# plain dotted version of 1-4 integers with no leading zeros and no suffix. They
# reject the "-<version_code>".
export EXTENSION_VERSION="$WARP_VERSION_BASE"


# rebuild warpctl with the `WARP_*` env vars so we have the binary properly versioned
(cd $BUILD_HOME/warp/warpctl && make)
error_trap 'build warpctl'


builder_message "Build all \`${EXTERNAL_WARP_VERSION}\`"


# Push the ur.xyz page dates committed before the web checks, as ur.io's are
# below. If main has advanced, the release keeps the checked commit and the next
# one renews the dates on the newer main.
(cd "$BUILD_HOME/web" &&
    if [[ "$(git rev-parse HEAD)" != "$WEB_SOURCE_HEAD" ]]; then
        if git push origin HEAD:refs/heads/main; then
            git update-ref refs/heads/main HEAD "$WEB_SOURCE_HEAD" &&
                git checkout --quiet main
        else
            push_result=$?
            if git fetch --no-tags --no-recurse-submodules origin refs/heads/main &&
                remote_main=$(git rev-parse --verify FETCH_HEAD) &&
                [[ "$remote_main" != "$WEB_SOURCE_HEAD" ]] &&
                git merge-base --is-ancestor "$WEB_SOURCE_HEAD" "$remote_main"; then
                builder_message "web main advanced. Continuing with the checked web commit."
            else
                builder_message 'ur.xyz page dates push failed. A verified main advance is required to continue.'
                exit "$push_result"
            fi
        fi
    fi)
error_trap 'ur.xyz page dates update push'


# push the connect IP table update (generated before the tests above) to connect
# main, stamped with the release version, before the version branches below are
# cut from it. Stage only the generated tables, never a blanket add; a table
# left out would stay modified and fail the next build's connect pull.
if [ "$CONNECT_IP_UPDATE" ]; then
    (cd $BUILD_HOME/connect &&
        git add ip_security_cfaa_block.go ip_security_messaging_meta.go ip_blocker_block.go &&
        if ! git diff --cached --quiet; then
            git commit -m "${EXTERNAL_WARP_VERSION} ip security and blocker update" &&
            git_push_generated_paths --main-wins ip_security_cfaa_block.go ip_security_messaging_meta.go ip_blocker_block.go
        fi)
    error_trap 'connect ip update push'
fi


# Push the content and page dates together with the site outputs regenerated
# by ur.io/astro's preflight: docs/API and their public mirrors, examples, stats,
# legal/pricing, app locales, agent/feed files and image/font derivatives.
# Keep this scope explicit: source files (including the separately maintained
# changelog and desktop release metadata) and original media are not outputs.
# A preexisting staged edit belongs to its author, not this generated commit.
# The image rebuild uses the candidate's checked source. A rebase here could
# silently adopt unchecked sources or invalidate the generated outputs.
# Commit off main so a concurrent push leaves main ready to pull next time.
(cd "$WARP_HOME/mmm" &&
    if [[ "$(git rev-parse HEAD)" != "$MMM_CANDIDATE_HEAD" ]]; then
        builder_message 'mmm changed after the candidate build. Start a fresh release to check the latest mmm sources.'
        exit 1
    fi &&
    if ! git diff --cached --quiet; then
        builder_message 'error: mmm has preexisting staged changes; preserve them before the generated site commit'
        exit 1
    fi &&
    git add -- \
        ur.io/api/{bringyour,sidecar}.yml \
        ur.io/react/src/data/blog-media-accessibility.js \
        ur.io/react/src/data/content-dates.js \
        ur.io/react/src/data/page-dates.js \
        ur.io/react/src/data/docs.js \
        ur.io/react/src/data/docs-api-groups.js \
        ur.io/react/src/data/docs-assets.js \
        ur.io/react/src/data/docs-seo.js \
        ur.io/react/src/data/docs-i18n \
        ur.io/react/src/data/{openapi,openapi-sidecar}.js \
        ur.io/react/src/data/examples.js \
        ur.io/react/src/data/networkStats.js \
        ur.io/react/src/data/legal.js \
        ur.io/react/src/data/pricing.js \
        ur.io/react/src/i18n/app \
        ur.io/react/src/app/sidecar/connection/goAppToolchain.gen.js \
        ur.io/react/src/styles/fonts.generated.css \
        ur.io/{react,astro}/public/{docs-assets,docs-md,blog-md,fonts/subsets,outages-md} \
        ur.io/{react,astro}/public/{about,agents,buy-data,changelog,index,install,outages,products}.md \
        ur.io/{react,astro}/public/{llms.txt,llms-full.txt,openapi.yml} \
        ur.io/{react,astro}/public/{blog,ar/blog,de/blog,es/blog,ru/blog,zh/blog}/rss.xml \
        ur.io/{react,astro}/public/images/home-hero-{768,1024,1440,2048}.webp &&
    # published while /docs/api's Sidecar section is open (react/src/config/sidecarApi.js)
    { [[ -z "$(git ls-files --cached --others -- ur.io/{react,astro}/public/sidecar-openapi.yml)" ]] ||
        git add -- ur.io/{react,astro}/public/sidecar-openapi.yml; } &&
    if ! git diff --cached --quiet; then
        git checkout --quiet --detach "$MMM_CANDIDATE_HEAD" || exit $?
        git commit -m "${EXTERNAL_WARP_VERSION} ur.io content and page dates update" || exit $?
        if git push origin HEAD:refs/heads/main; then
            git update-ref refs/heads/main HEAD "$MMM_CANDIDATE_HEAD" &&
                git checkout --quiet main
        else
            push_result=$?
            if git fetch --no-tags --no-recurse-submodules origin refs/heads/main &&
                remote_main=$(git rev-parse --verify FETCH_HEAD) &&
                [[ "$remote_main" != "$MMM_CANDIDATE_HEAD" ]] &&
                git merge-base --is-ancestor "$MMM_CANDIDATE_HEAD" "$remote_main"; then
                # Seal the checked source and its generated outputs together.
                git checkout --quiet -b "v${EXTERNAL_WARP_VERSION}" || exit $?
                builder_message "mmm main advanced. Continuing with the checked MMM commit on local v${EXTERNAL_WARP_VERSION}."
            else
                # Keep the generated files as unstaged edits for the next run.
                git reset --mixed --quiet "$MMM_CANDIDATE_HEAD" &&
                    git checkout --quiet main || exit $?
                builder_message 'mmm generated-site push failed. A verified main advance is required to continue.'
                exit "$push_result"
            fi
        fi
    fi)
error_trap 'ur.io content and page dates update push'


# push the regenerated localizations (generated before the tests above) to each
# app repo's main, stamped with the release version, before the version branches
# below are cut from them. Stage only the generated paths — never a blanket add:
# these are app repos, and `git add .` here would sweep any unrelated working-tree
# change into the release commit. Guarding on the *staged* diff also means a build
# where nothing changed pushes nothing.
# android's res/xml/locales_config.xml lists the languages of those catalogs
# (the per-app language settings, Android 13 and later), and apple's
# <language>.lproj/AppShortcuts.strings hold the App Shortcuts phrases: the
# generator writes both, and one it creates or changes and nobody stages leaves
# the checkout dirty, which the next release's pull refuses. ls-files names
# only the ones that are new or changed, so neither add can match nothing.
(cd $BUILD_HOME/android &&
    git add 'app/app/src/main/res/values*/strings.xml' $(git ls-files --others --modified --exclude-standard -- app/app/src/main/res/xml/locales_config.xml) &&
    if ! git diff --cached --quiet; then
        git commit -m "${EXTERNAL_WARP_VERSION} localizations update" &&
        git_push_generated_paths --main-wins 'app/app/src/main/res/values*/strings.xml' app/app/src/main/res/xml/locales_config.xml
    fi)
error_trap 'android localizations push'
(cd $BUILD_HOME/apple &&
    git add app/network/Shared/Resources/Localizable.xcstrings $(git ls-files --others --modified --exclude-standard -- 'app/network/Shared/Resources/*.lproj/AppShortcuts.strings') &&
    if ! git diff --cached --quiet; then
        git commit -m "${EXTERNAL_WARP_VERSION} localizations update" &&
        git_push_generated_paths --main-wins app/network/Shared/Resources/Localizable.xcstrings 'app/network/Shared/Resources/*.lproj/AppShortcuts.strings'
    fi)
error_trap 'apple localizations push'
(cd $BUILD_HOME/windows &&
    git add app/src/App/Strings &&
    if ! git diff --cached --quiet; then
        git commit -m "${EXTERNAL_WARP_VERSION} localizations update" &&
        git_push_generated_paths --main-wins app/src/App/Strings
    fi)
error_trap 'windows localizations push'
(cd $BUILD_HOME/linux &&
    git add app/po &&
    if ! git diff --cached --quiet; then
        git commit -m "${EXTERNAL_WARP_VERSION} localizations update" &&
        git_push_generated_paths --main-wins app/po
    fi)
error_trap 'linux localizations push'


(cd $BUILD_HOME/connect && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'connect prepare version branch'
(cd $BUILD_HOME/operator-core && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'operator-core prepare version branch'
(cd $BUILD_HOME/sidecar && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'sidecar prepare version branch'
(cd $BUILD_HOME/sdk && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'sdk prepare version branch'
(cd $BUILD_HOME/android && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'android prepare version branch'
(cd $BUILD_HOME/apple && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'apple prepare version branch'
(cd $BUILD_HOME/windows && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'windows prepare version branch'
(cd $BUILD_HOME/linux && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'linux prepare version branch'
(cd $BUILD_HOME/openwrt && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'openwrt prepare version branch'
(cd $BUILD_HOME/sn && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'sn prepare version branch'
(cd $BUILD_HOME/server && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'server prepare version branch'
(cd $BUILD_HOME/web && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'web prepare branch'
(cd $BUILD_HOME/warp && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'warp prepare branch'
(cd $BUILD_HOME/glog && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'glog prepare branch'
(cd $BUILD_HOME/quic-go && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'quic-go prepare branch'
(cd $BUILD_HOME/proxy && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'proxy prepare branch'
(cd $BUILD_HOME/userwireguard && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'userwireguard prepare branch'
(cd $BUILD_HOME/goidenticons && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'goidenticons prepare branch'
(cd $BUILD_HOME/extension && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'extension prepare branch'
(cd $BUILD_HOME/localizations && git checkout -b v${EXTERNAL_WARP_VERSION})
error_trap 'localizations prepare branch'


# apple branch, edit xcodeproject

(cd $BUILD_HOME/apple &&
    $BUILD_SED -i "s|\(MARKETING_VERSION *= *\).*;|\1${WARP_VERSION_BASE};|g" app/app.xcodeproj/project.pbxproj &&
    $BUILD_SED -i "s|\(CURRENT_PROJECT_VERSION *= *\).*;|\1${WARP_VERSION_CODE};|g" app/app.xcodeproj/project.pbxproj)
error_trap 'apple edit settings'

(cd $BUILD_HOME/android &&
    echo -n "
warp.version=$WARP_VERSION_BASE
warp.version_code=$WARP_VERSION_CODE
" > app/local.properties &&
    git add app/local.properties -f)
error_trap 'android edit settings'


# metadata -- THE STORE CHANGELOG
#
# What this replaced: a straight `cp pending.txt <version code>.txt`. pending.txt
# is a static one-liner that nobody has edited in months, so every changelog this
# repo has ever published is byte-identical -- 1025763520, 1025613560, 1025339670
# and 1025223880 all read "- Bug and performance fixes.". all/changelog.py builds
# the note out of the actual commits between the last release's submodule pins and
# the ones this release is about to tag. `--to worktree` because at this point in
# the run the new release is not committed or tagged yet: every submodule is
# sitting on the main HEAD it was pulled to, which is exactly what will be pinned.
#
# 500 CHARACTERS, and the generator does the trimming, not the store. fdroidserver
# sets char_limits['whatsNew'] = 500 and update.py slices `text[:limit]` with no
# warning and no error, so an over-long note is published cut mid-sentence and
# nothing anywhere says so. Play's cap is the same 500 and it rejects rather than
# truncates. The generator packs whole bullets inside that budget; nothing here
# can produce a half-sentence.
#
# THE STATIC CHANGELOG ALWAYS COMES FIRST. It is the release note every app
# bundles (localizations release-notes/latest.yaml, the text tapping the version
# in Account opens), rendered as plain text by `node gen/release-notes.mjs
# --text`: its intro, then its sections' headings over "- " bullets. It prefaces
# every note this block writes -- each storefront's note, the short view and the
# full changelog -- and the changelog generated from the commits follows it,
# inside whatever budget the static changelog leaves. With the generated
# changelog turned off (BUILD_URIO_CHANGELOG=0) the static changelog is the whole
# of every note: changelog.py --static-only writes the same files, in the same
# formats and limits, without reading any Git history. Only when it is off AND
# the release note has no text is nothing written. (pending.txt, the old
# human-written headline, is retired: one note, written once, in one place.)
#
# Every attempted render and its requested release inputs are required. Failed
# generation must not silently substitute earlier generated notes. The ur.io
# website consumes separately maintained metadata. The generator uses local Git
# and has a hard zero-request API budget, independent of the exported token.
#
# THE ABI-SPLIT FILENAMES are the other half of this, and they are why F-Droid
# shows no changelog for this app at all today. fdroiddata's
# com.bringyour.network.yml carries `VercodeOperation: ['%c + 2', '%c + 3']`, so
# F-Droid builds and indexes version codes base+2 and base+3, while this block was
# writing only <base>.txt. fdroidserver matches changelog files by EXACT filename
# -- update.py's `f == str(CurrentVersionCode) + '.txt'` and its
# `int(base) in [b["versionCode"] for b in builds]` -- so 42 of the 45 builds in
# that recipe have no changelog and f-droid.org renders none. Writing the same
# text under each offset fixes that with no fdroiddata change needed. The offsets
# are read from FDROID_VERSION_CODE_OFFSETS rather than hardcoded a third time,
# because fdroiddata owns them and a third ABI would silently break this again.
# default.txt is fdroidserver's documented fallback (update.py: used only when no
# version-specific entry was set, so it can never clobber a real one) and costs one
# more cp: if the offsets ever drift, F-Droid degrades to a present-but-generic
# note instead of a blank one.
FDROID_VERSION_CODE_OFFSETS="${FDROID_VERSION_CODE_OFFSETS:-0 2 3}"
BUILD_CHANGELOG_STORE="${TMPDIR:-/tmp}/urnetwork-changelog-${EXTERNAL_WARP_VERSION}.txt"
BUILD_CHANGELOG_STATIC="${TMPDIR:-/tmp}/urnetwork-changelog-static-${EXTERNAL_WARP_VERSION}.txt"
# exported: github_finalize_release() below reads it, long after this block
export BUILD_CHANGELOG_FULL="${TMPDIR:-/tmp}/urnetwork-changelog-${EXTERNAL_WARP_VERSION}.md"
# IN THE REPO, not in TMPDIR, unlike the two above. The android note has a home
# already (metadata/en-US/changelogs, which F-Droid reads off this repository);
# the apple, windows and linux notes had nowhere to be, and a note that exists
# only in a Slack message during the run is a note nobody can find on the day
# they submit. `git add .` below carries the whole tree into the release commit
# and the release tag, so every published version can be traced to the exact
# text that was offered for it.
# One directory, one file per audience, every file prefixed with the version code
# so the directory is a browsable per-release archive that sorts chronologically --
# the same key metadata/en-US/changelogs/<versionCode>.txt already uses. Exported:
# github_finalize_release() links the _Full.md and inlines the _Simple.txt.
export BUILD_NOTES_DIR="$BUILD_HOME/changelogs"
export BUILD_NOTES_PREFIX="$WARP_VERSION_CODE"
rm -f "$BUILD_CHANGELOG_STORE" "$BUILD_CHANGELOG_FULL" "$BUILD_CHANGELOG_STATIC"
error_trap 'clear generated changelog outputs'
for note_output in Full.md Simple.txt Android.txt Apple.txt Windows.txt Linux.xml; do
    rm -f "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_$note_output"
    error_trap 'clear generated release note'
done
# The localizations checkout is on the main this release pins, and its codegen
# above already validated the note, so a failure here is a real one.
builder_message "rendering the static changelog from the localizations release note"
(cd "$BUILD_HOME/localizations" && node gen/release-notes.mjs --text) > "$BUILD_CHANGELOG_STATIC"
error_trap 'render the static changelog'
changelog_mode=
if [ "${BUILD_URIO_CHANGELOG:-1}" = 1 ]; then
    builder_message "generating the changelog for \`${EXTERNAL_WARP_VERSION}\`"
    python3 "$BUILD_HOME/all/changelog.py" \
        --repo "$BUILD_HOME" \
        --api-limit 0 \
        --to worktree \
        --to-label "v${EXTERNAL_WARP_VERSION}" \
        --static "$BUILD_CHANGELOG_STATIC" \
        --store-out "$BUILD_CHANGELOG_STORE" \
        --notes-dir "$BUILD_NOTES_DIR" \
        --notes-prefix "$BUILD_NOTES_PREFIX" \
        --full-out "$BUILD_CHANGELOG_FULL"
    error_trap 'generate changelog'
    changelog_mode=generated
elif [ -s "$BUILD_CHANGELOG_STATIC" ]; then
    builder_message "the generated changelog is off (BUILD_URIO_CHANGELOG disabled): the release notes are the static changelog alone"
    python3 "$BUILD_HOME/all/changelog.py" \
        --static-only \
        --to-label "v${EXTERNAL_WARP_VERSION}" \
        --static "$BUILD_CHANGELOG_STATIC" \
        --store-out "$BUILD_CHANGELOG_STORE" \
        --notes-dir "$BUILD_NOTES_DIR" \
        --notes-prefix "$BUILD_NOTES_PREFIX" \
        --full-out "$BUILD_CHANGELOG_FULL"
    error_trap 'write the static changelog notes'
    changelog_mode=static
else
    builder_message "skipping release-body/store changelog generation (BUILD_URIO_CHANGELOG disabled, and the release note has no text)"
fi
if [ "$changelog_mode" ]; then
    require_build_artifacts "$BUILD_CHANGELOG_STORE" "$BUILD_CHANGELOG_FULL" \
        "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Full.md" \
        "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Simple.txt" \
        "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Android.txt" \
        "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Apple.txt" \
        "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Windows.txt" \
        "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Linux.xml"
    error_trap 'generated changelog artifacts'
fi
if [ "$changelog_mode" ] && [ -s "$BUILD_CHANGELOG_STORE" ]; then
    # ${=...} so zsh word-splits the offset list; zsh does not split on
    # whitespace by default the way bash does.
    for changelog_offset in ${=FDROID_VERSION_CODE_OFFSETS}; do
        cp \
            "$BUILD_CHANGELOG_STORE" \
            "$BUILD_HOME/metadata/en-US/changelogs/$((WARP_VERSION_CODE+changelog_offset)).txt"
        error_trap 'stage versioned Android changelog'
    done
    cp \
        "$BUILD_CHANGELOG_STORE" \
        "$BUILD_HOME/metadata/en-US/changelogs/default.txt"
    error_trap 'stage default Android changelog'
    # $( ) rather than backticks: this nests a command substitution inside a
    # double-quoted string that already contains backticks (the Slack code
    # fence), and backticks cannot nest there. `wc -m` counts CHARACTERS, which
    # is the unit both stores enforce -- `wc -c` would under-report the moment a
    # commit subject carries an em dash or a non-ASCII name.
    builder_message "store changelog ($(wc -m < "$BUILD_CHANGELOG_STORE" | tr -d ' ')/500 chars):
\`\`\`
$(cat "$BUILD_CHANGELOG_STORE")
\`\`\`"
fi


# metadata -- THE OTHER THREE STOREFRONTS
#
# The block above handles android, and android alone: 500 characters of plain
# text, written under the offset filenames F-Droid matches by. The other three
# stores are not that. Their limits are 4000 (App Store Connect), 1500 (Partner
# Center) and none at all (AppStream, which is not even text -- it is markup
# inside urnetwork/linux's metainfo XML, and appstreamcli gates that repo's build
# on it). changelog.py --notes-dir writes one file per storefront, each in
# its own format at its own limit; see AUDIENCES in all/changelog.py for the
# citation behind every one of those numbers.
#
# Each file is that app's own changes first, then the shared sdk/connect changes
# after a boundary marker, so whoever submits can delete the tail in one motion
# if that store's reviewers do not need it. changelogs/README.md says which
# field each file is pasted into.
#
# NOT UNDER metadata/. That tree belongs to F-Droid: fdroidserver globs
# `build/[A-Za-z]*/metadata/[a-z][a-z]*` and then os.walk()s it, matching
# changelog files by bare filename at any depth, so an apple or windows note
# dropped in there would either overwrite the real en-US note or invent a locale
# in the F-Droid index. changelogs/ is a sibling and is invisible to that glob.
#
# The required generated notes were verified above. Stage each opted-in copy
# with a checked status rather than reporting a failed copy as success.
if [ "$changelog_mode" ] && [ -d "$BUILD_NOTES_DIR" ]; then
    for store_note in \
        "Android.txt:Play Console -> release notes (pasted by hand), 500 chars. The unattended F-Droid copy is under metadata/en-US/changelogs/" \
        "Apple.txt:App Store Connect -> What's New in This Version (iOS and macOS), 4000 chars" \
        "Windows.txt:Partner Center -> Store listings -> What's new in this version, 1500 chars" \
        "Linux.xml:urnetwork/linux metainfo <release><description>, AppStream XML"
    do
        # ${x%%:*} / ${x#*:} rather than `cut`: no subprocess, and the field is
        # a path that must not be word-split.
        store_note_path="$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_${store_note%%:*}"
        require_build_artifacts "$store_note_path"
        error_trap 'generated storefront note'
        builder_message "store note ${store_note%%:*} ($(wc -m < "$store_note_path" | tr -d ' ') chars) -- ${store_note#*:}:
\`\`\`
$(cat "$store_note_path")
\`\`\`"
    done

    # THE LINUX FRAGMENT HAS TO TRAVEL, and it has to travel in the repository
    # rather than as a build flag. The metainfo is installed by exactly one
    # channel -- the Flatpak -- and Flathub builds that manifest on ITS OWN
    # infrastructure, where nothing in this pipeline runs. A meson option passed
    # from all/linux/build-arch.sh would therefore be absent on the one channel
    # that ships the file; packaging/flatpak/com.bringyour.network.yml already
    # documents that trap for -Dapp_version. So the fragment is copied INTO the
    # linux checkout, where git_commit() (which does `git add .` on the version
    # branch) carries it to urnetwork/linux the same way app/po already travels.
    #
    # ONLY IF THAT REPO HAS OPTED IN. The handshake is the destination file
    # already existing: urnetwork/linux commits it once, together with the meson
    # fs.read() that substitutes it into the metainfo template, and from then on
    # every release refreshes it. Until then this says so and changes nothing --
    # dropping an unreferenced file into another repository's tree is not this
    # script's call to make.
    linux_release_description="$BUILD_HOME/linux/app/packaging/release-description.xml"
    if [ -s "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Linux.xml" ]; then
        if [ -e "$linux_release_description" ]; then
            cp "$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Linux.xml" "$linux_release_description"
            error_trap 'stage Linux release description'
            builder_message "linux release description staged into app/packaging/release-description.xml"
        else
            builder_message "note: urnetwork/linux has no app/packaging/release-description.xml, so the generated AppStream release description was not staged there. It is in changelogs/${BUILD_NOTES_PREFIX}_Linux.xml in this repo, ready for whoever wires the meson side. Build will continue."
        fi
    fi
fi


fi # full-run source preparation; resume never replays transformations

go_apps_check
error_trap 'the toolchain of Go apps is not the one this release began with'

go_mod_edit_module () {
    go mod edit -module=$1${GO_MOD_SUFFIX} &&
    go_edit_require $1
}

go_mod_edit_require () {
    go_mod_drop_require $1 &&
    go mod edit -require=$1${GO_MOD_SUFFIX}@v${EXTERNAL_WARP_VERSION} &&
    go_edit_require $1
}

go_mod_edit_gvisor () {
    go mod edit -replace="gvisor.dev/gvisor=github.com/urnetwork/gvisor@$GVISOR_GO_VERSION"
}

# The nginx front ends share the selected Warp, including the replacements
# needed by its Connect log scrubber. Go ignores replacements in dependencies.
nginx_release_workspace () {
    local dir
    dir=$(mktemp -d "${TMPDIR:-/tmp}/urnetwork-nginx-gowork.XXXXXX") || return $?
    (cd "$dir" &&
        GOWORK=off go work init "$BUILD_HOME/web" "$WARP_HOME/mmm/mmm" &&
        go work edit \
            "-replace=github.com/urnetwork/warp=$BUILD_HOME/warp" \
            "-replace=github.com/pion/sctp=$BUILD_HOME/connect/sctp" \
            "-replace=gvisor.dev/gvisor=$BUILD_HOME/gvisor" go.work) || return $?
    print -r -- "$dir/go.work"
}

go_mod_drop_require () {
    go mod edit -dropreplace=$1 &&
    go mod edit -droprequire=$1
}

# Drop each directory replacement whose target is the given sibling checkout or
# lies inside it, such as SN's ../server/third_party/pgx. A module that
# drops its requirement on a sibling released after it drops these too: that
# sibling's own fork later moves its trees into vNNNN, so a kept target would
# be gone by the time this module's commands are built.
go_mod_drop_replaces_into () {
    local root="${1%/}"
    local replaced old_module
    replaced=$(go mod edit -json | jq -r --arg root "$root" '
        .Replace[]?
        | select(.New.Version == null)
        | select(.New.Path == $root or (.New.Path | startswith($root + "/")))
        | .Old.Path + (if .Old.Version == null then "" else "@" + .Old.Version end)
    ') || return $?
    for old_module in ${(f)replaced}; do
        go mod edit "-dropreplace=$old_module" || return $?
    done
}

# Rewrite the quoted import paths of module $1 to its versioned path, in Go
# source and in Makefiles (gomobile bind's package arguments). Go source kept
# under a second extension, *.go.*, is Go source too: the sdk's gobind embeds
# callback_exception_android.go.txt and writes it into the android binding.
# Left unversioned, its "github.com/urnetwork/glog" resolved from the module
# proxy beside glog/v2026, and from 2026.12.5 on libgojni.so linked both and
# panicked at load (flag redefined: log_dir). go_link_check refuses that link.
go_edit_require () {
    find . \( -iname '*.go' -o -iname '*.go.*' -o -iname 'Makefile' \) -type f -exec $BUILD_SED -i "s|\"$1\"|\"$1${GO_MOD_SUFFIX}\"|g" {} \;
}

go_edit_require_subpackages () {
    find . \( -iname '*.go' -o -iname '*.go.*' -o -iname 'Makefile' \) -type f -exec $BUILD_SED -i "/\/v[0-9]\+/! s|\"$1\([^\"]*\)\"|\"$1${GO_MOD_SUFFIX}\1\"|g" {} \;
}

# Run from a repository's top after the root's go_edit_require_subpackages, given the root's module
# path and go_mod_fork's arguments. go_mod_fork leaves each named tree beside the versioned module, and
# one holding a go.mod is a module of its own that is never tagged, so its packages keep their
# unversioned paths. The root's pass rewrote every quoted path under the root, these modules' own
# included, and the root's tag holds none of them: sdk/cgo's tests import .../sdk/cgo/abitest, and
# cgo's tidy would stop the release after sdk's tag is pushed (QD-1004). So each one's paths go back
# to its own, by whole path elements, in every Go file and Makefile of the tree. A sed that fails
# fails the step, before the root's tag.
go_edit_restore_nested_modules () {
    local root="$1"
    shift
    local tree
    local -a expressions
    for tree in "$@"; do
        if [ -f "$tree/go.mod" ]; then
            expressions+=(-e "s|\"${root//./\\.}${GO_MOD_SUFFIX}/${tree//./\\.}\([/\"]\)|\"$root/$tree\1|g")
        fi
    done
    if [ -n "$GO_MOD_SUFFIX" ] && (( ${#expressions} > 0 )); then
        find . \( -iname '*.go' -o -iname 'Makefile' \) -type f -exec $BUILD_SED -i "${expressions[@]}" {} +
    fi
}

go_mod_fork_rebase_local_replaces () {
    local module_dir="v${GO_MOD_VERSION}"
    local go_mod_json
    go_mod_json=$(cd "$module_dir" && go mod edit -json) || return $?

    # The fork moves go.mod one directory deeper. Parent-relative replacements
    # need to climb one more level and follow any target moved by an earlier
    # sibling fork. A child-relative replacement only needs rebasing when its
    # target stayed at the repository root, as happens for a nested module or an
    # explicitly preserved release tree. Targets that moved with this module
    # and replacements to module versions retain their original meaning.
    local local_replaces
    local_replaces=$(printf '%s\n' "$go_mod_json" | jq -r '
        .Replace[]?
        | select(.New.Version == null)
        | select(
            .New.Path == "." or
            .New.Path == ".." or
            (.New.Path | startswith("./")) or
            (.New.Path | startswith("../"))
          )
        | [
            (.Old.Path + (if .Old.Version == null then "" else "@" + .Old.Version end)),
            .New.Path
          ]
        | @tsv
    ') || return $?

    local old_module new_path target_root target_suffix
    while IFS=$'\t' read -r old_module new_path; do
        if [ -n "$old_module" ]; then
            if [[ "$new_path" == "." || "$new_path" == ./* ]]; then
                # A child target that is still below the versioned module moved
                # with it. Only a target left beside vNNNN needs a new ../.
                if [ -e "$module_dir/$new_path" ] || [ -L "$module_dir/$new_path" ]; then
                    continue
                fi
                if [ ! -e "$new_path" ] && [ ! -L "$new_path" ]; then
                    continue
                fi
                if [ "$new_path" = "." ]; then
                    new_path=".."
                else
                    new_path="../${new_path#./}"
                fi
            else
                # A sibling may already have moved its root module and trees
                # such as SN's third_party into vNNNN. Walk toward that module
                # root to find the relocated target. Existing nested modules
                # and preserved trees still resolve at their original paths.
                if [ ! -f "$new_path/go.mod" ]; then
                    target_root="$new_path"
                    target_suffix=""
                    while [[ "$target_root" == ".." || "$target_root" == ../* ]]; do
                        if [ -f "$target_root/$module_dir/go.mod" ] && \
                           [ -f "$target_root/$module_dir$target_suffix/go.mod" ]; then
                            new_path="$target_root/$module_dir$target_suffix"
                            break
                        fi
                        [ "$target_root" != ".." ] || break
                        target_suffix="/${target_root##*/}$target_suffix"
                        target_root="${target_root%/*}"
                    done
                fi
                new_path="../$new_path"
            fi
            (cd "$module_dir" && go mod edit "-replace=${old_module}=${new_path}") || return $?
        fi
    done <<< "$local_replaces"
}

go_mod_fork_prepare () {
    if [ $GO_MOD_VERSION != 0 ] && [ $GO_MOD_VERSION != 1 ]; then
        local temp
        temp=`mktemp -d` || return $?
        for f in *; do
            if [ ! -e "$f/go.mod" ] && [ ! -e "$f/v${GO_MOD_VERSION}/go.mod" ]; then
                fork_dir=1
                for t in "$@"; do
                    if [[ "$f" =~ "^($t)\$" ]]; then
                        fork_dir=
                    fi
                done
                if [[ "$fork_dir" ]]; then
                    mv "$f" "$temp" || return $?
                fi
            fi
        done
        $BUILD_SED -i '/^retract/d' "$temp/go.mod" || return $?
        mv "$temp" v${GO_MOD_VERSION} || return $?
        # Arguments naming a top-level tree leave that tree beside the versioned
        # module (the original behavior above). Arguments containing a slash are
        # paths within a moved tree; carve those back out after the fork. This is
        # for repository data that belongs in the release tag but not in the Go
        # module zip.
        for t in "$@"; do
            if [[ "$t" == */* ]] && [ -e "v${GO_MOD_VERSION}/$t" ]; then
                mkdir -p "${t%/*}" || return $?
                mv "v${GO_MOD_VERSION}/$t" "$t" || return $?
            fi
        done
        go_mod_fork_rebase_local_replaces || return $?
    fi
}

go_mod_fork_tidy () {
    if [ $GO_MOD_VERSION != 0 ] && [ $GO_MOD_VERSION != 1 ]; then
        # the go go.sum needs to be updated
        (cd v${GO_MOD_VERSION} && go mod tidy && go get -t ./...)
    fi
}

go_mod_fork () {
    go_mod_fork_prepare "$@" &&
    go_mod_fork_tidy
}

go_mod_fork_update () {
    if [ $GO_MOD_VERSION != 0 ] && [ $GO_MOD_VERSION != 1 ]; then
        # the go go.sum needs to be updated for the forked mods
        if [ ! -e "$1/go.mod" ]; then
            echo "missing forked module: $1/go.mod" >&2
            return 1
        fi
        (cd "$1" && go mod tidy && go get -t ./...)
    fi
}


# cli is a module of its own that is never tagged, so a package of its keeps its unversioned path:
# cli/ur, its program, imports the library beside it, and sdk/cgo, whose Windows and Linux libraries
# run ur's daemon in the apps' own process, imports it from there. The root's pass has written
# .../sidecar/v2026/cli, which the root's tag does not hold. Run from the top of a repository that
# names cli, after the root's go_edit_require_subpackages. It is a function of its own because
# go_edit_restore_nested_modules looks for the module below the working directory, and sdk's is
# beside it.
sidecar_cli_restore_paths () {
    if [ -n "$GO_MOD_SUFFIX" ]; then
        find . \( -iname '*.go' -o -iname 'Makefile' \) -type f -exec $BUILD_SED -i "s|\"github\.com/urnetwork/sidecar${GO_MOD_SUFFIX}/cli\([/\"]\)|\"github.com/urnetwork/sidecar/cli\1|g" {} +
    fi
}

# The sidecar repository's release, as named functions so that its tests run this
# code and not a copy of it. One repository holds three things: the root module,
# smtpproof, which is a module of its own with its own tag, and cli and mlsinterop,
# which stay in place and are never tagged.
#
# go_edit_require_subpackages skips only a line already holding /vN, so in every
# repository that names smtpproof its rewrite runs before the root's. The other way
# round writes .../sidecar/v2026/smtpproof, a package that does not exist.
#
# go_mod_edit_module changes the go.mod in its working directory while the seds walk
# the whole tree, so each nested go.mod takes its own edits below. cli's own paths go
# back after the root's pass. A subpackage of mlsinterop/ would be rewritten as one of
# the root's: keep it one package.
#
# The generated .pb.go files are committed and go through the seds like any other
# Go file. protoc never runs on a version branch, so one module identity registers
# each descriptor once.
#
# Run in sidecar/. The design documents stay beside the module, as server's
# sim-latency baseline does, so they stay out of every consumer's module cache.
#
# third_party/ stays there too (QD-920, owner decision 278). It holds QD-193's
# go-smtp fork and mox subset, each a module of its own, so neither rides in the
# root's zip either way, and at the top every development replace of them keeps
# resolving: go_mod_fork rebases the root's ./third_party/X to ../third_party/X
# and smtpproof's ../third_party/X to ../../third_party/X, cli's and mlsinterop's
# ../third_party/X stand for sidecar_cli_release_edit's tidy, and server's, sn's
# and sdk's ../sidecar/third_party/X stand. Moved into v2026/, cli's and
# mlsinterop's would point at nothing and their tidy would stop the release.
sidecar_release_edit () {
    [ -n "$WARP_VERSION" ] &&
    go_edit_require_subpackages github.com/urnetwork/sidecar/smtpproof &&
    go_mod_edit_module github.com/urnetwork/sidecar &&
    go_edit_require_subpackages github.com/urnetwork/sidecar &&
    sidecar_cli_restore_paths &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    # operator-core's tag (owner decision 251); coretest's paths before the root's, as smtpproof's are
    go_edit_require_subpackages github.com/urnetwork/operator-core/coretest &&
    go_mod_edit_require github.com/urnetwork/operator-core &&
    go_edit_require_subpackages github.com/urnetwork/operator-core &&
    # Binaries carry the version with its +, as sdk's does. sed reports nothing when
    # it misses, and a release must not ship a ur that prints no version.
    $BUILD_SED -i "s/Version string = \"\"/Version string = \"${WARP_VERSION}\"/g" sidecar.go &&
    grep -Fq "Version string = \"${WARP_VERSION}\"" sidecar.go &&
    go_mod_fork 'design' 'research_notes' 'third_party' 'DESIGN.*' 'HANDOFF\.md' 'FEEDBACK-SYSTEM\.md'
}

# Run in sidecar/smtpproof, once the root's tag is pushed for this tidy to resolve.
# The root's seds have already rewritten this tree's imports.
smtpproof_release_edit () {
    go_mod_edit_module github.com/urnetwork/sidecar/smtpproof &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/sidecar &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/operator-core &&
    go_mod_fork
}

# Go reads a nested module's versions from tags under its directory, and leaves the
# /vNNNN directory out of that tag's name, so the module at smtpproof/v2026 is tagged
# smtpproof/v<version>.
smtpproof_git_tag () {
    local commit
    commit=$(git rev-parse HEAD) || return $?
    release_git_tag "smtpproof/v${EXTERNAL_WARP_VERSION}" "$commit"
}

# Run in sidecar/, once both tags are pushed. Neither module moves or is tagged, so
# the replaces still climb correctly and go_mod_fork has nothing to do.
sidecar_cli_release_edit () {
    local module
    for module in cli mlsinterop; do
        (cd "$module" &&
            go_mod_edit_gvisor &&
            go_mod_edit_require github.com/urnetwork/sidecar/smtpproof &&
            go_mod_edit_require github.com/urnetwork/sidecar &&
            go_mod_edit_require github.com/urnetwork/connect &&
            go_mod_edit_require github.com/urnetwork/glog &&
            go_mod_edit_require github.com/urnetwork/quic-go &&
            go_mod_edit_require github.com/urnetwork/operator-core &&
            go mod tidy) || return $?
    done
}

# Run in sidecar/ after sidecar_release_edit. A published tag is immutable, so the
# root's is pushed before smtpproof tidies against it, smtpproof's before cli tidies
# against both, and neither later commit may change a tagged module's tree.
sidecar_release_publish () {
    local root_tree smtpproof_tree
    git_commit &&
    root_tree=$(git rev-parse "HEAD:v${GO_MOD_VERSION}") &&
    git_tag &&
    (cd smtpproof && smtpproof_release_edit) &&
    git_commit &&
    smtpproof_tree=$(git rev-parse "HEAD:smtpproof/v${GO_MOD_VERSION}") &&
    smtpproof_git_tag &&
    sidecar_cli_release_edit &&
    git_commit &&
    test "$root_tree" = "$(git rev-parse "HEAD:v${GO_MOD_VERSION}")" &&
    test "$smtpproof_tree" = "$(git rev-parse "HEAD:smtpproof/v${GO_MOD_VERSION}")"
}

# What each module that requires sidecar adds to its release edit. server, sdk and
# sdk's build and js, whose phone apps and page prove their own outside mail, add
# smtpproof's two lines first, which is why this does not name smtpproof.
sidecar_release_consumer_edit () {
    go_mod_edit_require github.com/urnetwork/sidecar &&
    go_edit_require_subpackages github.com/urnetwork/sidecar &&
    sidecar_cli_restore_paths
}

# What each module that requires operator-core adds to its release edit (owner decision 251), every
# module that requires sidecar among them, since sidecar's root requires operator-core. coretest's
# paths go before the root's, which skip a line already holding /vN, so a test that imports coretest
# names coretest's own tag. Only the root's require is rewritten here: a module that requires coretest
# for its tests rewrites that require itself.
operator_core_release_consumer_edit () {
    go_edit_require_subpackages github.com/urnetwork/operator-core/coretest &&
    go_mod_edit_require github.com/urnetwork/operator-core &&
    go_edit_require_subpackages github.com/urnetwork/operator-core
}

# Go reads a nested module's versions from tags under its directory, as for smtpproof, so the module
# at operator-core's coretest/v2026 is tagged coretest/v<version>.
coretest_git_tag () {
    local commit
    commit=$(git rev-parse HEAD) || return $?
    release_git_tag "coretest/v${EXTERNAL_WARP_VERSION}" "$commit"
}


# Go versions can't be taken back: whoever asked a module proxy for one keeps
# getting it. What a release can do is say in its go.mod which versions not to use
# (retract). go reads those lines from the newest version only, so every release
# has to repeat them. go refuses such a line in a module path without the major
# version, so they can't stand in go.mod on main.
GO_MOD_RETRACT_REASON="doesn't build outside URnetwork's own repositories; use a newer version"

# Write a retract line for versions $2 to $3 into the go.mod in folder $1.
go_mod_retract () {
    printf '\nretract [%s, %s] // %s\n' "$2" "$3" "$GO_MOD_RETRACT_REASON" >> "$1/go.mod"
}

# The first and last version of each retract line of the go.mod $1.
go_mod_retracted () {
    go mod edit -json "$1" | jq -r '.Retract[]? | "\(.Low) \(.High)"'
}

# The retract lines of the previous release of the module in folder $1, from its
# tag on origin. The highest version code is the newest release.
go_mod_retracted_before () {
    local dir="$1" previous before try
    for try in 1 2 3; do
        previous=$(git ls-remote --tags --refs origin "refs/tags/v${GO_MOD_VERSION}.*") && break
        (( try < 3 )) || return 1
        sleep 5
    done
    previous=$(print -r -- "$previous" | sed -n 's|^.*refs/tags/\(v[0-9]*\.[0-9]*\.[0-9]*-[0-9]*\)$|\1|p' | sort -t- -k2,2n | tail -1)
    [[ -n "$previous" ]] || return 0
    before=$(mktemp -d) || return $?
    git fetch --quiet --no-tags origin "refs/tags/$previous" &&
        git show "FETCH_HEAD:$dir/go.mod" > "$before/go.mod" &&
        go_mod_retracted "$before/go.mod"
}

# Settle the Go version that the repository in this folder is about to tag.
# $1 is the module without its major version. The module's edit is done, and
# nothing of it is committed yet.
#
# all/gomodulecheck builds and starts a program with it in a project outside our
# repositories. The version starts out as taken back, and only that check's
# success removes the line, so a check that is itself broken counts as failed.
# Then `go get <module>@latest` goes on giving the last good version, and this
# release goes on: its own later modules need the tag.
go_mod_settle () {
    local module="$1${GO_MOD_SUFFIX}" version="v${EXTERNAL_WARP_VERSION}"
    local dir="v${GO_MOD_VERSION}" saved known before line result
    saved=$(mktemp) && cp "$dir/go.mod" "$saved" || return $?

    known=$(awk -v module="$1" -v major="v${GO_MOD_VERSION}." \
        '$1 == module && index($2, major) == 1 { print $2, $3 }' "$BUILD_HOME/all/go-retracted.txt") ||
        builder_message "WARNING: all/go-retracted.txt is unreadable, so \`$module\` \`$version\` doesn't name the older broken versions"
    before=$(go_mod_retracted_before "$dir") ||
        builder_message "WARNING: the previous release's go.mod is unreadable, so \`$module\` \`$version\` may not name every broken version"
    # in the order of the bytes, so that every machine writes the same go.mod
    printf '%s\n%s\n' "$known" "$before" | awk 'NF == 2' | LC_ALL=C sort -u | while read -r line; do
        go_mod_retract "$dir" ${=line}
    done

    go_mod_retract "$dir" "$version" "$version"
    if result=$(GOWORK=off GOFLAGS= go -C "$BUILD_HOME/all" run ./gomodulecheck "$module" "$version" "$PWD" 2>&1) &&
        go mod edit "-dropretract=$version" "$dir/go.mod"; then
        print -r -- "$result"
    else
        print -r -- "$result"
        print -r -- "THE GO MODULE CHECK FAILED: $module $version takes itself back in its go.mod"
        builder_message "WARNING: \`$module\` \`$version\` doesn't pass the check of a project outside our repositories. The release goes on. For Go users this version takes itself back: \`go get $module@latest\` keeps the last good one. The reason is in the build log."
    fi

    # The tag must hold a go.mod that go can read, whatever happened above.
    if ! go mod edit -json "$dir/go.mod" > /dev/null; then
        cp "$saved" "$dir/go.mod" || return $?
        go_mod_retract "$dir" "$version" "$version"
        builder_message "WARNING: the retract lines of \`$module\` \`$version\` were unreadable. This version takes itself back and names no other."
    fi
    rm -f "$saved"
}


npm_edit_module () {
    jq --arg p "$1" --arg v "$EXTERNAL_WARP_VERSION" '.dependencies.[$p] = $v' package.json > package.json.2 && mv package.json.2 package.json
    jq --arg p "$1" --arg v "$EXTERNAL_WARP_VERSION" '.packages.[""].dependencies.[$p] = $v' package-lock.json > package-lock.json.2 && mv package-lock.json.2 package-lock.json
    jq --arg p "$1" 'del(.packages.["node_modules/" + $p])' package-lock.json > package-lock.json.2 && mv package-lock.json.2 package-lock.json
}

# Set this fork's own package version. Defaults to EXTERNAL_WARP_VERSION (a valid
# npm pre-release version). Pass an explicit version for targets like the browser
# extension whose manifest must use the bare, store-compatible EXTENSION_VERSION.
# Optional package/version pairs use the fresh-cache install helper for exact
# dependencies that this release just published and proved ready.
npm_fork_version () {
    local v
    if [ "$#" -gt 0 ]; then
        v="$1"
        shift
    else
        v="$EXTERNAL_WARP_VERSION"
    fi
    jq --arg v "$v" '.version = $v' package.json > package.json.2 && mv package.json.2 package.json
    jq --arg v "$v" '.version = $v' package-lock.json > package-lock.json.2 && mv package-lock.json.2 package-lock.json
    jq --arg v "$v" '.packages.[""].version = $v' package-lock.json > package-lock.json.2 && mv package-lock.json.2 package-lock.json
    # update package-lock.json
    if [ "$#" -gt 0 ]; then
        "$BUILD_HOME/all/npm-install-ready.zsh" "$@"
    else
        npm install
    fi
}

npm_fork () {
    npm_fork_version "$EXTERNAL_WARP_VERSION"
}

npm_fork_update () {
    for f in *; do
        if [ -e "$f/package.json" ] && [[ "$f" =~ "^($1)\$" ]]; then
            jq --arg v "$EXTERNAL_WARP_VERSION" '.version = $v' $f/package.json > $f/package.json.2 && mv $f/package.json.2 $f/package.json
            jq --arg v "$EXTERNAL_WARP_VERSION" '.version = $v' $f/package-lock.json > $f/package-lock.json.2 && mv $f/package-lock.json.2 $f/package-lock.json
            jq --arg v "$EXTERNAL_WARP_VERSION" '.packages.[""].version = $v' $f/package-lock.json > $f/package-lock.json.2 && mv $f/package-lock.json.2 $f/package-lock.json
            # update package-lock.json
            (cd $f && npm install)
        fi
    done
}

# note npm publishing requires a build unlike go publishing, which just requires the git tag
npm_publish () {
    local package_name="$1"
    local package_version="$2"

    if [ -e "Makefile" ]; then
        make || return $?
    else
        npm ci && npm run build --if-present || return $?
    fi
    if [ "$SDK_NPM_PUBLISH" = yes ]; then
        "$BUILD_HOME/all/npm-publish-ready.zsh" \
            "$package_name" "$package_version" \
            npm publish --tag nightly
    else
        builder_message "skipping npm publication: no publishing credentials"
    fi
}


git_commit () {
    git add . &&
    if ! (git diff --quiet && git diff --cached --quiet); then
        git commit -m "${EXTERNAL_WARP_VERSION}" &&
        # The SDK makes a second release-branch commit after publishing the
        # same-named immutable module tag. Spell out the remote heads ref so
        # Git never has to choose between refs/heads/v... and refs/tags/v....
        git push -u origin "HEAD:refs/heads/v${EXTERNAL_WARP_VERSION}"
    fi
}

# Create and push the annotated release tag for the current version.
#
# A version is published at most once, so a tag that already exists on origin means
# something is wrong (a re-run, or a version-code collision). Fail loudly instead of
# silently overwriting it -- this also avoids fighting a published immutable-release
# tag lock.
#
git_tag () {
    local tag="v${EXTERNAL_WARP_VERSION}"
    local commit
    commit=$(git rev-parse HEAD) || return $?
    release_git_tag "$tag" "$commit"
}

# Create and push v<version>-fdroid-ready on the degoogled commit that
# v<version>-ungoogle records: F-Droid can rebuild this version.
#
# F-Droid verifies its build against the github-flavor APKs in the v<version>,
# v<version+2> and v<version+3> releases. Those tags and the -ungoogle tag are
# all pushed BEFORE the builds, so a run that fails part way leaves tags whose
# releases have no APK. This tag is pushed only after every one of those APKs is
# published.
#
# It does not start F-Droid's build. fdroiddata has
# `UpdateCheckMode: Tags .+-fdroid$`, so F-Droid builds every version with a tag
# that ends in -fdroid, and its users get each of them. The release program
# pushes that tag when a version is released, and only where this one is.
git_tag_fdroid_ready () {
    local tag="v${EXTERNAL_WARP_VERSION}-fdroid-ready"
    local source_tag="v${EXTERNAL_WARP_VERSION}-ungoogle"
    local commit
    commit=$(git rev-parse "${source_tag}^{commit}") || return $?
    release_git_tag "$tag" "$commit"
}

# F-Droid rebuilds the github flavor at this path and compares its APKs with
# the published ones byte for byte. all/build-fdroid.sh builds at the same path
# (fdroid_release_tag_test.go keeps the two equal).
FDROID_BUILD_PATH=/home/vagrant/build/com.bringyour.network

# Succeed only when each APK given holds a libgojni.so, and every local
# directory recorded in the Go module info of each one lies under
# FDROID_BUILD_PATH.
#
# gomobile writes its generated go.mod with absolute replace paths and
# -trimpath leaves them alone, so the build tree's path is part of libgojni.so.
# An APK built anywhere else differs from F-Droid's rebuild and can never
# verify, so its version must not get the -fdroid-ready tag, without which it is
# never released on F-Droid. This catches, for example, a resumed run whose F-Droid APKs were
# built before all/build-fdroid.sh moved to F-Droid's path.
fdroid_build_path_check () {
    local apk library module_info replacement extracted
    local -a libraries
    local failed=0
    [ "$#" -gt 0 ] || return 2
    for apk in "$@"; do
        extracted=$(mktemp -d "${TMPDIR:-/tmp}/fdroid-build-path.XXXXXXXX") || return $?
        unzip -q -o "$apk" 'lib/*/libgojni.so' -d "$extracted" 2> /dev/null
        libraries=("$extracted"/lib/*/libgojni.so(N))
        if (( ${#libraries} == 0 )); then
            builder_message "error: ${apk:t} is missing or has no libgojni.so"
            failed=1
        fi
        for library in "${libraries[@]}"; do
            if ! module_info=$(go version -m "$library" 2>&1); then
                builder_message "error: cannot read the Go module info of ${library#$extracted/} in ${apk:t}: $module_info"
                failed=1
                continue
            fi
            for replacement in ${(f)"$(print -r -- "$module_info" | awk -F '\t' '$2 == "=>" && substr($3, 1, 1) == "/" { print $3 }')"}; do
                [ -n "$replacement" ] || continue
                if [[ "$replacement" != "$FDROID_BUILD_PATH"/* ]]; then
                    builder_message "error: ${library#$extracted/} in ${apk:t} was built from \`$replacement\`, outside F-Droid's build path \`$FDROID_BUILD_PATH\`"
                    failed=1
                fi
            done
        done
        rm -rf -- "$extracted"
    done
    return $failed
}


# Connect's scripts move with its Go module on the release branch.
provider_release_scripts_dir="$BUILD_HOME/connect${GO_MOD_SUFFIX}/scripts"
provider_release_scripts=(
    "$provider_release_scripts_dir/Provider_Install_Linux.sh"
    "$provider_release_scripts_dir/Provider_Install_macOS.sh"
    "$provider_release_scripts_dir/Provider_Install_Win32.ps1"
    "$provider_release_scripts_dir/urnet-tools.ps1"
    "$provider_release_scripts_dir/urnetwork-updater.ps1"
)

if [[ -z "${BUILD_RESUME:-}" ]]; then
(cd $BUILD_HOME/glog &&
    go_mod_edit_module github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/glog)
error_trap 'glog edit'


(cd $BUILD_HOME/glog && 
    git_commit &&
    git_tag)
error_trap 'glog push branch'


# URnetwork's quic-go is a module of its own, like glog: renamed in place to
# github.com/urnetwork/quic-go/v2026 and tagged before connect, whose fork tidy
# resolves it at this version.
(cd $BUILD_HOME/quic-go &&
    go_mod_edit_module github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/quic-go)
error_trap 'quic-go edit'


(cd $BUILD_HOME/quic-go && 
    git_commit &&
    git_tag)
error_trap 'quic-go push branch'


# Modules are versioned in dependency order, breadth-first from the leaves.
# userwireguard and goidenticons require no URnetwork module, like glog and
# quic-go, so they are tagged with them, before connect.
(cd $BUILD_HOME/userwireguard &&
    go_mod_edit_module github.com/urnetwork/userwireguard &&
    go_edit_require_subpackages github.com/urnetwork/userwireguard)
error_trap 'userwireguard edit'

(cd $BUILD_HOME/userwireguard &&
    git_commit &&
    git_tag)
error_trap 'userwireguard push branch'


(cd $BUILD_HOME/goidenticons &&
    go_mod_edit_module github.com/urnetwork/goidenticons &&
    go_edit_require_subpackages github.com/urnetwork/goidenticons)
error_trap 'goidenticons edit'

(cd $BUILD_HOME/goidenticons &&
    git_commit &&
    git_tag)
error_trap 'goidenticons push branch'


(cd $BUILD_HOME/connect &&
    go_mod_edit_module github.com/urnetwork/connect &&
    go_mod_edit_gvisor &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go mod edit -dropretract '[v0.0.1, v0.1.13]' &&
    go_mod_fork 'api')
error_trap 'connect edit'

require_build_artifacts "${provider_release_scripts[@]}"
error_trap 'required provider release scripts after Connect module fork'

(cd $BUILD_HOME/connect &&
    go_mod_settle github.com/urnetwork/connect)
error_trap 'connect Go version'

(cd $BUILD_HOME/connect && 
    git_commit &&
    git_tag)
error_trap 'connect push branch'


# operator-core, the host contract between server and its extensions (owner decision 251; sidecar's
# DESIGN.md §4.9): after connect's step and before proxy's and sidecar's, rewritten to .../operator-core/v2026 and
# tagged as connect is. coretest, its test-only module, goes with it as smtpproof goes with sidecar:
# its paths rewritten before the root's, then tagged coretest/v<version> once the root's tag is pushed
# for its tidy to resolve, with the root's tagged tree left as it was.
(cd $BUILD_HOME/operator-core &&
    go_edit_require_subpackages github.com/urnetwork/operator-core/coretest &&
    go_mod_edit_module github.com/urnetwork/operator-core &&
    go_edit_require_subpackages github.com/urnetwork/operator-core &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go_mod_fork)
error_trap 'operator-core edit'

(cd $BUILD_HOME/operator-core &&
    git_commit &&
    operator_core_tagged_module_tree=`git rev-parse HEAD:v${GO_MOD_VERSION}` &&
    git_tag &&
    (cd coretest &&
        go_mod_edit_module github.com/urnetwork/operator-core/coretest &&
        go_mod_edit_gvisor &&
        go_mod_edit_require github.com/urnetwork/operator-core &&
        go_mod_edit_require github.com/urnetwork/connect &&
        go_mod_edit_require github.com/urnetwork/glog &&
        go_mod_edit_require github.com/urnetwork/quic-go &&
        go_mod_fork) &&
    git_commit &&
    coretest_git_tag &&
    test "$operator_core_tagged_module_tree" = `git rev-parse HEAD:v${GO_MOD_VERSION}`)
error_trap 'operator-core push branch'


(cd $BUILD_HOME/proxy &&
    go_mod_edit_module github.com/urnetwork/proxy &&
    go_mod_edit_gvisor &&
    go_edit_require_subpackages github.com/urnetwork/proxy &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/userwireguard &&
    go_edit_require_subpackages github.com/urnetwork/userwireguard &&
    go_mod_fork)
error_trap 'proxy edit'

(cd $BUILD_HOME/proxy && 
    git_commit &&
    git_tag)
error_trap 'proxy push branch'


(cd $BUILD_HOME/sidecar &&
    sidecar_release_edit)
error_trap 'sidecar edit'

(cd $BUILD_HOME/sidecar &&
    sidecar_release_publish)
error_trap 'sidecar push branch'

# The rules run from the moved module, against the tree that was tagged (Makefile).
(cd $BUILD_HOME/sidecar/v${GO_MOD_VERSION} &&
    make check)
error_trap 'sidecar make check'


# The android binding and the desktop c abi (sdk/cgo) build the sdk's hotspot
# proxy (sdk/hotspot), which imports the proxy repo, and it brings userwireguard:
# both modules require the tagged proxy and userwireguard. The js module builds
# no package that imports it, so it needs neither. The desktop c abi alone also
# links sidecar/cli, ur's daemon, which runs in the Windows and Linux apps' own
# process: cli stays an untagged module beside it. smtpproof's tag comes to all
# four: the sdk itself requires it.
(cd $BUILD_HOME/sdk/build &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/goidenticons &&
    go_mod_edit_require github.com/urnetwork/sidecar/smtpproof &&
    go_edit_require_subpackages github.com/urnetwork/sidecar/smtpproof &&
    sidecar_release_consumer_edit &&
    operator_core_release_consumer_edit &&
    go_mod_edit_require github.com/urnetwork/proxy &&
    go_mod_edit_require github.com/urnetwork/userwireguard &&
    go_mod_edit_require github.com/urnetwork/sdk)
error_trap 'sdk build edit'

(cd $BUILD_HOME/sdk/cgo &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/goidenticons &&
    go_mod_edit_require github.com/urnetwork/sidecar/smtpproof &&
    sidecar_release_consumer_edit &&
    operator_core_release_consumer_edit &&
    go_mod_edit_require github.com/urnetwork/proxy &&
    go_mod_edit_require github.com/urnetwork/userwireguard &&
    go_mod_edit_require github.com/urnetwork/sdk)
error_trap 'sdk cgo edit'

(cd $BUILD_HOME/sdk/js &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/sidecar/smtpproof &&
    go_edit_require_subpackages github.com/urnetwork/sidecar/smtpproof &&
    sidecar_release_consumer_edit &&
    operator_core_release_consumer_edit &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/sdk)
error_trap 'sdk js edit'

# NOTE the sdk is a gomobile/cgo-bound *library*, so there is no `main` to carry
# the version the way the sn cli tools do. sdk.Version is a `const`, which the
# linker's -X cannot patch (it only rewrites writable `var`s) -- so instead of a
# no-op -X we inject the version straight into the source below. This is
# deliberate and fork-proof: baking it into the source sidesteps the module
# rename (github.com/urnetwork/sdk -> .../sdk/v<N>) that would silently break a
# hardcoded -X <pkgpath>.Version after the fork. Every sdk build path (android
# aar, apple xcframework, cgo desktop) picks the version up from this one edit.
(cd $BUILD_HOME/sdk &&
    go_mod_edit_module github.com/urnetwork/sdk &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/goidenticons &&
    go_mod_edit_require github.com/urnetwork/proxy &&
    go_mod_edit_require github.com/urnetwork/userwireguard &&
    go_mod_edit_require github.com/urnetwork/sidecar/smtpproof &&
    go_edit_require_subpackages github.com/urnetwork/sidecar/smtpproof &&
    sidecar_release_consumer_edit &&
    operator_core_release_consumer_edit &&
    go_edit_require_subpackages github.com/urnetwork/sdk &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/goidenticons &&
    go_edit_require_subpackages github.com/urnetwork/proxy &&
    $BUILD_SED -i "s/Version string = \"\"/Version string = \"${WARP_VERSION}\"/g" sdk.go &&
    # The trees that stay beside the versioned module, named once. build, cgo, js and packaging are
    # modules of their own, never tagged, so their paths go back to their own after the root's
    # rewrite above (QD-1004).
    sdk_kept_trees=('build' 'cgo' 'js' 'packaging' 'python' 'ruby' 'rust' 'csharp' 'java' 'kotlin' 'swift') &&
    go_edit_restore_nested_modules github.com/urnetwork/sdk "${sdk_kept_trees[@]}" &&
    go_mod_fork "${sdk_kept_trees[@]}")
error_trap 'sdk edit'

(cd $BUILD_HOME/sdk &&
    go_mod_settle github.com/urnetwork/sdk)
error_trap 'sdk Go version'

(cd $BUILD_HOME/sdk &&
    git_commit &&
    sdk_tagged_module_tree=`git rev-parse HEAD:v${GO_MOD_VERSION}` &&
    git_tag &&
    go_mod_fork_update 'build' &&
    go_mod_fork_update 'cgo' &&
    go_mod_fork_update 'js' &&
    npm_fork_update 'js' &&
    # These are nested build/npm modules and are excluded from the tagged root
    # Go module. Preserve their generated locks on the release branch without
    # moving the already-published root module tag.
    git_commit &&
    test "$sdk_tagged_module_tree" = `git rev-parse HEAD:v${GO_MOD_VERSION}`)
error_trap 'sdk push branch'

# Package-manager release configuration lives beside the JS SDK publication.
# Native publishers run after the required platform jobs, using this run's
# artifact manifest. Swift/Carthage and Rust wait for public GitHub asset URLs.
export SDK_PACKAGE_VERSION="$EXTERNAL_WARP_VERSION"
export SDK_PACKAGE_CHANNEL="${SDK_PACKAGE_CHANNEL:-nightly}"
sdk_package_stage plan
error_trap 'sdk package publishing plan'
SDK_NPM_PUBLISH="$(go -C "$BUILD_HOME/sdk/packaging" run . credential npm)"
error_trap 'npm SDK publishing credential check'

(cd "$BUILD_HOME/sdk/js" &&
    make package check-package &&
    go_link_check "$BUILD_HOME/sdk/js/wasm" &&
    make publish)
error_trap 'js-sdk publish'
# npm has the package under a second name, `urnetwork`. The release needs only
# the first, so a failed upload of the second is a warning with npm's reason.
sdk_npm_name="$BUILD_HOME/sdk/js/release/npm-name.json"
if [[ -f "$sdk_npm_name" ]]; then
    sdk_npm_name_failed=$(jq -r --arg version "$EXTERNAL_WARP_VERSION" 'select(.version == $version) | .failed // empty | split("\n")[0][:400]' "$sdk_npm_name" 2>/dev/null) ||
        sdk_npm_name_failed="its result is unreadable"
    if [[ -n "$sdk_npm_name_failed" ]]; then
        builder_message "warning: npm \`urnetwork\` was not published for \`${EXTERNAL_WARP_VERSION}\`: ${sdk_npm_name_failed}; see factury/release plan --channel sdk-npm"
    fi
fi


(cd $BUILD_HOME/sn &&
    go_mod_edit_module github.com/urfoundation/sn &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/sdk &&
    go_mod_edit_require github.com/urnetwork/goidenticons &&
    # Drop the local-development server requirement. Integration tools that
    # need unpublished server packages stay outside the versioned module below;
    # remaining library tests can resolve an already-published server version.
    go_mod_drop_require github.com/urnetwork/server &&
    # Server's requirements go with it. SN imports neither module itself, and its
    # tidy below takes the root's tag from the SDK's module.
    go_mod_drop_require github.com/urnetwork/sidecar/smtpproof &&
    go_mod_drop_require github.com/urnetwork/sidecar &&
    # operator-core comes with sidecar through the SDK's tag; its tidy below takes the tag from there
    go_mod_drop_require github.com/urnetwork/operator-core &&
    # SN builds the server checkout's third_party copies (pgx, go-redis) so it
    # compiles against server main. Drop those replacements with the server
    # edge: the server's fork below moves third_party into
    # server/vNNNN before the SN commands are built, and the provider,
    # validator and snclaim keep building with the upstream modules.
    go_mod_drop_replaces_into ../server &&
    go_mod_edit_require github.com/urnetwork/proxy &&
    go_mod_edit_require github.com/urnetwork/userwireguard &&
    go_edit_require_subpackages github.com/urfoundation/sn &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/sdk &&
    go_edit_require_subpackages github.com/urnetwork/goidenticons &&
    go_edit_require_subpackages github.com/urnetwork/server &&
    go_edit_require_subpackages github.com/urnetwork/proxy &&
    go_edit_require_subpackages github.com/urnetwork/userwireguard &&
    # These integration tools exercise server source changes before its tag
    # exists. Preserve their source and tests beside the versioned SN module in
    # the Git release so tidy does not require unpublished server APIs. Server
    # can then depend on the immutable SN tag.
    go_mod_fork 'sim-testnet' 'scripts/server-fixture')
error_trap 'sn edit'

(cd $BUILD_HOME/sn &&
    git_commit &&
    git_tag)
error_trap 'sn push branch'


(cd $BUILD_HOME/server &&
    go_mod_edit_module github.com/urnetwork/server &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/goidenticons &&
    go_mod_edit_require github.com/urnetwork/proxy &&
    go_mod_edit_require github.com/urnetwork/userwireguard &&
    go_mod_edit_require github.com/urnetwork/sdk &&
    go_mod_edit_require github.com/urfoundation/sn &&
    go_mod_edit_require github.com/urnetwork/sidecar/smtpproof &&
    go_edit_require_subpackages github.com/urnetwork/sidecar/smtpproof &&
    sidecar_release_consumer_edit &&
    operator_core_release_consumer_edit &&
    go_edit_require_subpackages github.com/urnetwork/server &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/goidenticons &&
    go_edit_require_subpackages github.com/urnetwork/proxy &&
    go_edit_require_subpackages github.com/urnetwork/userwireguard &&
    go_edit_require_subpackages github.com/urnetwork/sdk &&
    go_edit_require_subpackages github.com/urfoundation/sn &&
    go_mod_fork)
error_trap 'server edit'

(cd $BUILD_HOME/server &&
    git_commit &&
    git_tag)
error_trap 'server push branch'


# URnetwork for OpenWrt builds its urnetwork program against the modules tagged
# above, like SN's commands: its go.mod requires their versioned paths at this
# release and its imports name them. Nothing imports the openwrt module, so it
# keeps its path and is not forked. Its sibling replacements go with the
# requirements, but ../connect/sctp stays, as in SN and the sdk. The tidy
# records the module graph of this release, including any dependency the
# siblings took since openwrt's go.mod was last tidied on main.
(cd $BUILD_HOME/openwrt &&
    go_mod_edit_gvisor &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_edit_require github.com/urnetwork/glog &&
    go_mod_edit_require github.com/urnetwork/quic-go &&
    go_mod_edit_require github.com/urnetwork/sdk &&
    go_mod_edit_require github.com/urnetwork/goidenticons &&
    go_edit_require_subpackages github.com/urnetwork/connect &&
    go_edit_require_subpackages github.com/urnetwork/glog &&
    go_edit_require_subpackages github.com/urnetwork/quic-go &&
    go_edit_require_subpackages github.com/urnetwork/sdk &&
    go_edit_require_subpackages github.com/urnetwork/goidenticons &&
    go mod tidy)
error_trap 'openwrt edit'

(cd $BUILD_HOME/openwrt &&
    git_commit &&
    git_tag)
error_trap 'openwrt push branch'


(cd $BUILD_HOME/android && 
    git_commit &&
    git_tag)
error_trap 'android push branch'


(cd $BUILD_HOME/apple &&
    git_commit &&
    git_tag)
error_trap 'apple push branch'


(cd $BUILD_HOME/windows &&
    git_commit &&
    git_tag)
error_trap 'windows push branch'


(cd $BUILD_HOME/linux &&
    git_commit &&
    git_tag)
error_trap 'linux push branch'


(cd $BUILD_HOME/web &&
    git_commit &&
    git_tag)
error_trap 'web push branch'


# Warp's load balancer uses the same log identifier hasher as Connect.
# The development replacements for Connect, glog and quic-go point at
# module roots that move into versioned subdirectories during preparation.
(cd "$BUILD_HOME/warp" &&
    go_mod_edit_require github.com/urnetwork/connect &&
    go_mod_drop_require github.com/urnetwork/glog &&
    go_mod_drop_require github.com/urnetwork/quic-go &&
    go_mod_edit_gvisor &&
    go mod tidy)
error_trap 'warp release dependencies'

(cd $BUILD_HOME/warp &&
    git_commit &&
    git_tag)
error_trap 'warp push branch'

nginx_check_work=$(nginx_release_workspace)
error_trap 'prepare nginx release workspace'
GOWORK="$nginx_check_work" GOOS=linux GOARCH=arm64 go -C "$BUILD_HOME/web" build -o "${nginx_check_work:h}/" ./web ./manager &&
    GOWORK="$nginx_check_work" GOOS=linux GOARCH=arm64 go -C "$WARP_HOME/mmm/mmm" build -o "${nginx_check_work:h}/mmm" .
error_trap 'compile web, manager and MMM against release Warp'
rm -rf "${nginx_check_work:h}"


(cd $BUILD_HOME/localizations &&
    npm_fork &&
    git_commit &&
    git_tag)
error_trap 'localizations edit'

(cd $BUILD_HOME/localizations &&
    npm_publish @urnetwork/localizations "$EXTERNAL_WARP_VERSION")
error_trap 'localizations push branch'


(cd $BUILD_HOME/extension &&
    # The extension does not depend on the @urnetwork/sdk npm package: it
    # builds against the sibling $BUILD_HOME/sdk/js checkout of this run (its
    # TS source, and the wasm `make package` built above; see the extension's
    # sdk-source.ts), so only localizations is pinned here.
    # No registry version was created when npm credentials were absent. Keep
    # the extension's existing registry pins in that case, so it can still build.
    if [ "$SDK_NPM_PUBLISH" = yes ]; then
        # npm acknowledges a publish before registry metadata and its tarball
        # are necessarily available. Prove the exact dependency with fresh
        # caches before npm install resolves the extension lock; the readiness
        # helper retries only the expected bounded ETARGET/E404 propagation
        # window. npm_fork_version then uses separate fresh caches and retries
        # only an ETARGET naming this exact dependency.
        "$BUILD_HOME/all/npm-package-ready.zsh" \
            @urnetwork/localizations "$EXTERNAL_WARP_VERSION" &&
        npm_edit_module @urnetwork/localizations &&
        npm_fork_version "$EXTENSION_VERSION" \
            @urnetwork/localizations "$EXTERNAL_WARP_VERSION"
    else
        builder_message "npm publication skipped; extension retains its current registry dependencies" &&
        npm_fork_version "$EXTENSION_VERSION"
    fi)
error_trap 'extension edit'

# Both browser builds regenerate tracked public/_locales files. The generator
# prefers this run's sibling localizations checkout over the pinned npm package.
# Materialize its output after dependency preparation and before committing and
# sealing the extension, so later prebuilds reproduce the committed bytes.
(cd "$BUILD_HOME/extension" && node scripts/build-locales.js)
error_trap 'extension localizations codegen'

(cd $BUILD_HOME/extension && 
    git_commit &&
    git_tag)
error_trap 'extension push branch'


(cd $BUILD_HOME &&
    git add . &&
    git commit -m "${EXTERNAL_WARP_VERSION}" &&
    git_push_generated_paths --main-wins . &&
    git_tag)
error_trap 'push branch'
# version code variants for the github flavor
(cd $BUILD_HOME &&
    WARP_VERSION_CODE=$(($WARP_VERSION_CODE+2))
    EXTERNAL_WARP_VERSION="${WARP_VERSION_BASE}-${WARP_VERSION_CODE}" &&
    git_tag)
error_trap 'push +2 branch'
(cd $BUILD_HOME &&
    WARP_VERSION_CODE=$(($WARP_VERSION_CODE+3))
    EXTERNAL_WARP_VERSION="${WARP_VERSION_BASE}-${WARP_VERSION_CODE}" &&
    git_tag)
error_trap 'push +3 branch'

(umask 077; mkdir -p "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION")
error_trap 'private release state directory'
cp "$WEB_CANDIDATE_RECEIPT" "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/web-candidate.json" &&
    cp "$MMM_CANDIDATE_RECEIPT" "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/mmm-candidate.json"
error_trap 'retain completed candidate receipts'
if [[ "$SDK_NPM_PUBLISH" = yes ]]; then
    (umask 077; mkdir -p "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/npm")
    error_trap 'private npm receipts directory'
    cp -p "$BUILD_HOME/sdk/js/release/artifacts/"*.tgz "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/npm/"
    error_trap 'retain published SDK npm tarballs'
    (cd "$BUILD_HOME/localizations" && npm pack --ignore-scripts --json --pack-destination "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/npm")
    error_trap 'retain published localizations npm tarball'
    python3 "$BUILD_HOME/all/release-publication.py" npm "$EXTERNAL_WARP_VERSION" "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/npm/"*.tgz
    error_trap 'verify exact published npm package integrity'
fi
release_prepared_paths
release_state seal "${RELEASE_PREPARED_OUTPUTS[@]}"
error_trap 'seal immutable release inputs and candidate gates'
fi # immutable release preparation is complete

# Definitions and derived values needed by both full and resumed invocations.
export RELEASE_STATE_VERSION="$EXTERNAL_WARP_VERSION"
export SDK_PACKAGE_VERSION="$EXTERNAL_WARP_VERSION"
SDK_NPM_PUBLISH="$(go -C "$BUILD_HOME/sdk/packaging" run . credential npm)"
error_trap 'npm SDK publishing credential check'


# Build release

release_prepared_paths
if [[ -n "${BUILD_RESUME:-}" ]]; then
    release_state restore-prepared "${RELEASE_PREPARED_OUTPUTS[@]}"
    error_trap 'restore verified preparation outputs'
fi
# The plan names the registries of the SDK this release was sealed with.
sdk_registries=$(jq -er '.registries | keys[]' "$BUILD_HOME/sdk/packaging/release/plan.json")
error_trap 'read sealed SDK registries'
for sdk_registry in ${(f)sdk_registries}; do
    sdk_expected=$(jq -r --arg registry "$sdk_registry" '.registries[$registry]' "$BUILD_HOME/sdk/packaging/release/plan.json")
    error_trap 'read sealed SDK publisher selection'
    sdk_actual=$(go -C "$BUILD_HOME/sdk/packaging" run . credential "$sdk_registry")
    error_trap 'read current SDK publisher availability'
    [[ ( "$sdk_expected" = true && "$sdk_actual" = yes ) || ( "$sdk_expected" = false && "$sdk_actual" = no ) ]]
    error_trap "SDK publisher $sdk_registry differs from sealed selection"
done
if [[ "$SDK_NPM_PUBLISH" = yes ]]; then
    python3 "$BUILD_HOME/all/release-publication.py" npm "$EXTERNAL_WARP_VERSION" "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/npm/"*.tgz
    error_trap 'verify retained exact npm publications'
fi
RELEASE_DOCKER_NAMESPACE=$(warpctl ls docker-namespace)
error_trap 'resolve release registry namespace'
[[ "$RELEASE_DOCKER_NAMESPACE" = bringyour ]]
error_trap 'production release requires bringyour registry namespace'

release_early_preflight "$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl" future
error_trap 'read-only deployment preflight for pinned release'

# GeoLite2 and ARIN databases (ip-databases.zsh), then the OFAC crypto
# addresses, before the draft release and the app builds, so an app build that
# fails later no longer skips these config data stages.
if release_build ip-databases "${BUILD_OUT:-$BUILD_HOME/out}/ip-databases/release-$WARP_VERSION"; then
refresh_ip_databases
error_trap 'GeoLite2, ARIN and subscriber evidence release update'
release_transition ip-databases
release_complete ip-databases "${BUILD_OUT:-$BUILD_HOME/out}/ip-databases/release-$WARP_VERSION"
fi

# OFAC crypto addresses (mmm/BTCPAY.md §17.5). The selected Server's cryptoctl
# downloads OFAC's SDN list and writes the table that server cryptosanctions
# screens crypto payments against. It is published as
# config/all/crypto/$WARP_VERSION, the release directory processes read (the
# newest), and the older directories are removed in the same commit. The list
# never stops a release: when cryptoctl does not build, or OFAC's download or
# data is refused, nothing is published, the last committed list stays the
# newest, and the release message says which list that is.
refresh_crypto_sanctions () {
    local config_root="$WARP_HOME/config"
    local crypto_root="$config_root/all/crypto"
    local crypto_target="$crypto_root/$WARP_VERSION"
    local crypto_out="${BUILD_OUT:-$BUILD_HOME/out}/crypto-sanctions"
    local crypto_work='' crypto_checkpoint='' crypto_summary='' crypto_failure=''
    local crypto_release='' crypto_date='' crypto_kept=''
    if [ -e "$crypto_target" ] || [ -L "$crypto_target" ]; then
        print -u2 -- "OFAC crypto address version already exists; existing versions are never replaced"
        return 1
    fi
    mkdir -p -- "$crypto_out" || return $?
    crypto_out=$(cd "$crypto_out" && pwd -P) || return $?
    crypto_checkpoint="$crypto_out/release-$WARP_VERSION"
    crypto_work=$(mktemp -d "$crypto_out/refresh.XXXXXXXX") || return $?
    if ! (cd "$BUILD_HOME/server${GO_MOD_SUFFIX:-}" &&
            go build -ldflags "-X main.Version=$WARP_VERSION" -o "$crypto_work/cryptoctl" ./cryptoctl); then
        crypto_failure='cryptoctl did not build from the selected Server (errors above)'
    elif ! crypto_summary=$("$crypto_work/cryptoctl" update --output "$crypto_work/table" --timeout 15m 2>"$crypto_work/update-errors.txt"); then
        cat -- "$crypto_work/update-errors.txt" >&2
        crypto_failure=$(tail -n 1 -- "$crypto_work/update-errors.txt") || crypto_failure=''
        crypto_failure="${crypto_failure:-cryptoctl update failed}"
    fi
    if [ -n "$crypto_failure" ]; then
        for crypto_release in "$crypto_root"/*(N/); do
            crypto_date=''
            if [ -r "$crypto_release/manifest.json" ]; then
                crypto_date=$(jq -r '.source.publish_date // empty' "$crypto_release/manifest.json" 2>/dev/null) || crypto_date=''
            fi
            crypto_kept+="${crypto_kept:+, }\`${crypto_release:t}\`${crypto_date:+ (OFAC SDN list of ${crypto_date})}"
        done
        if [ -n "$crypto_kept" ]; then
            crypto_kept="the last committed list stays selected: ${crypto_kept}"
        else
            crypto_kept='no list is committed, so screened crypto payments are held for review until one is'
        fi
        mkdir -- "$crypto_checkpoint" || return $?
        print -r -- "not refreshed: ${crypto_failure}; ${crypto_kept}" > "$crypto_checkpoint/summary.txt" || return $?
        builder_message "warning: OFAC crypto addresses not refreshed for \`${EXTERNAL_WARP_VERSION}\`: ${crypto_failure}; ${crypto_kept}"
        return 0
    fi
    if [ -e "$crypto_target" ] || [ -L "$crypto_target" ]; then
        print -u2 -- "OFAC crypto address version appeared during generation; nothing published"
        return 1
    fi
    mkdir -p -- "$crypto_root" || return $?
    mv -- "$crypto_work/table" "$crypto_target" || return $?
    for crypto_release in "$crypto_root"/*(N/); do
        [[ "${crypto_release:t}" = "$WARP_VERSION" ]] && continue
        rm -rf -- "$crypto_release" || return $?
    done
    (cd "$config_root" &&
        git add -A -- "all/crypto" &&
        if ! git diff --cached --quiet -- "all/crypto"; then
            git commit -m "${EXTERNAL_WARP_VERSION} OFAC crypto addresses" -- "all/crypto" &&
            git_push_generated_paths "all/crypto"
        fi) || return $?
    mkdir -- "$crypto_checkpoint" || return $?
    cp -R -- "$crypto_target" "$crypto_checkpoint/crypto" || return $?
    print -r -- "$crypto_summary" > "$crypto_checkpoint/summary.txt" || return $?
    builder_message "OFAC crypto addresses refreshed for \`${EXTERNAL_WARP_VERSION}\`: ${crypto_summary}"
}

if release_build crypto-sanctions "${BUILD_OUT:-$BUILD_HOME/out}/crypto-sanctions/release-$WARP_VERSION"; then
refresh_crypto_sanctions
error_trap 'OFAC crypto address release update'
release_transition crypto-sanctions
release_complete crypto-sanctions "${BUILD_OUT:-$BUILD_HOME/out}/crypto-sanctions/release-$WARP_VERSION"
fi

# The library of public skills that agents search on the device (skill-pack.zsh).
# It never stops a release.
if release_build skill-pack "${BUILD_OUT:-$BUILD_HOME/out}/skill-pack/release-$WARP_VERSION"; then
refresh_skill_pack
error_trap 'skill pack release update'
release_transition skill-pack
release_complete skill-pack "${BUILD_OUT:-$BUILD_HOME/out}/skill-pack/release-$WARP_VERSION"
fi

github_create_draft_release () {
    if [ "$1" ]; then
        PRE_RELEASE=true
    else
        PRE_RELEASE=false
    fi
    local release_commit
    release_commit=$(git -C "$BUILD_HOME" rev-parse "refs/tags/v${EXTERNAL_WARP_VERSION}^{commit}")
    error_trap 'resolve exact GitHub release commit'
    GITHUB_RELEASE=$(python3 "$BUILD_HOME/all/release-publication.py" release "$EXTERNAL_WARP_VERSION" "$release_commit" "$PRE_RELEASE")
    error_trap 'github create release'
    GITHUB_RELEASE_ID=$(jq -r .id <<< "$GITHUB_RELEASE") &&
        [[ "$GITHUB_RELEASE_ID" =~ '^[0-9]+$' ]]
    error_trap 'parse exact GitHub release ID'
    GITHUB_UPLOAD_URL="https://uploads.github.com/repos/urnetwork/build/releases/$GITHUB_RELEASE_ID/assets"
    echo "github upload to $GITHUB_UPLOAD_URL"
    VIRUSTOTAL_ARTIFACTS=()
}

github_release_upload () {
    require_build_artifacts "$2"
    error_trap "required github release artifact $1"
    local reconcile_status
    GITHUB_UPLOAD=$(python3 "$BUILD_HOME/all/release-publication.py" asset "$GITHUB_RELEASE_ID" "$1" "$2")
    reconcile_status=$?
    if (( reconcile_status == 0 )); then
        local retained_sha=$(shasum -a 256 "$2" | awk '{print $1}')
        VIRUSTOTAL_ARTIFACTS+=("|[$1](https://github.com/urnetwork/build/releases/download/v${EXTERNAL_WARP_VERSION}/$1)|\`$retained_sha\`|retained verified publication|")
        builder_sums_record "$1" "$2"
        error_trap "record the sha256 of $1"
        return 0
    elif (( reconcile_status != 10 )); then
        exit "$reconcile_status"
    fi
    virustotal "$1" "$2"

    # This transport preserves GitHub's response headers/message, retries
    # explicit rate-limit rejections, and aborts a connection that stalls. After
    # a stall, another transport failure or a 5xx it lists the release's assets:
    # an upload that landed counts, its own "starter" leftover is deleted, and
    # the upload is tried again within the retry budget. A duplicate asset or a
    # permanent authorization failure remains fail-closed.
    GITHUB_UPLOAD=$("$BUILD_HOME/all/github-release-upload.zsh" \
        "$GITHUB_UPLOAD_URL" "$1" "$2")
    error_trap "github release upload $1"
    # GitHub's answer to the upload must name this file, its size and its sha256.
    python3 "$BUILD_HOME/all/release-publication.py" uploaded "$GITHUB_RELEASE_ID" "$1" "$2" <<< "$GITHUB_UPLOAD" >/dev/null
    error_trap "verify published github release artifact $1"
    builder_sums_record "$1" "$2"
    error_trap "record the sha256 of $1"
}

# builder_sums_record NAME PATH: notes the sha256 of a file this release now
# has on GitHub, checked above, for the release's BUILDER-SHA256SUMS. The
# record is kept per version next to the other checkpoints, so a resumed run
# still lists what earlier runs uploaded. A file never leaves a draft, so the
# record only grows.
builder_sums_record () {
    local record="$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/builder-sums/record"
    mkdir -p "${record:h}" || return 1
    print -r -- "$(shasum -a 256 "$2" | awk '{print $1}')  $1" >> "$record"
}

# builder_sums_sign DIR: writes DIR/BUILDER-SHA256SUMS from the record and
# signs it with this machine's chip key into DIR/BUILDER-SHA256SUMS.sigs. The
# list's first line is "urnetwork-build-sums 1 v<version>"; then one
# "<sha256>  <name>" line per file, sorted by name. The signature covers the
# label urnetwork-build-1 (chipsign's build purpose), with no prompt. When a
# resumed run makes the same list, the earlier signature is kept: the chip's
# signatures differ each time, and a draft never takes a second file of the
# same name. On failure it returns 1 with the reason in builder_sums_problem.
builder_sums_sign () {
    local dir="$1"
    local record="$dir/record" list="$dir/BUILDER-SHA256SUMS" sigs="$dir/BUILDER-SHA256SUMS.sigs"
    local fresh="$dir/BUILDER-SHA256SUMS.new" signature duplicate
    builder_sums_problem=""
    if [[ -z "${BUILD_CHIPSIGN:-}" || -z "${BUILD_CHIP_KEY:-}" || -z "${BUILD_CHIP_KEY_ID:-}" ]]; then
        builder_sums_problem="BUILD_CHIPSIGN, BUILD_CHIP_KEY and BUILD_CHIP_KEY_ID are not set (xops builder/build.sh sets them)"
        return 1
    fi
    if [[ ! -x "$BUILD_CHIPSIGN" || ! -f "$BUILD_CHIP_KEY" ]]; then
        builder_sums_problem="no chip tool at $BUILD_CHIPSIGN, or no key file at $BUILD_CHIP_KEY"
        return 1
    fi
    if [[ ! -s "$record" ]]; then
        builder_sums_problem="no uploaded file of this release was recorded"
        return 1
    fi
    {
        print -r -- "urnetwork-build-sums 1 v${EXTERNAL_WARP_VERSION}"
        grep -v -E '  BUILDER-SHA256SUMS(\.sigs)?$' "$record" | LC_ALL=C sort -u -k2,2 -k1,1
    } > "$fresh" || {
        builder_sums_problem="could not write $fresh"
        return 1
    }
    duplicate=$(tail -n +2 "$fresh" | awk '{print $2}' | uniq -d | head -n 1)
    if [[ -n "$duplicate" ]]; then
        builder_sums_problem="two different files named $duplicate were uploaded"
        return 1
    fi
    if [[ -f "$list" && -f "$sigs" ]] && cmp -s "$fresh" "$list"; then
        rm -f "$fresh"
        return 0
    fi
    mv -f "$fresh" "$list" && rm -f "$sigs" || {
        builder_sums_problem="could not replace $list"
        return 1
    }
    signature=$("$BUILD_CHIPSIGN" sign --key "$BUILD_CHIP_KEY" --key-id "$BUILD_CHIP_KEY_ID" \
        --reason "Sign the nightly's list of its files" < "$list" 2> "$dir/chipsign.err") || {
        builder_sums_problem="the chip did not sign: $(tail -n 3 "$dir/chipsign.err" 2>/dev/null)"
        return 1
    }
    # an ML-DSA-87 signature is 4627 bytes: 6172 characters of base64
    if [[ ${#signature} -ne 6172 || "$signature" == *[!A-Za-z0-9+/=]* ]]; then
        builder_sums_problem="the chip tool returned something that is not an ML-DSA-87 signature"
        return 1
    fi
    print -r -- "urnetwork-signatures 1" > "$sigs" &&
        print -r -- "ml-dsa-87 $BUILD_CHIP_KEY_ID $signature" >> "$sigs" || {
        rm -f "$sigs"
        builder_sums_problem="could not write $sigs"
        return 1
    }
}

# builder_sums_publish [prerelease]: the last uploads to a draft, before it is
# published (factury H4, design 3.6 step 1). The release program trusts a
# file's hash only when GitHub's hash and this machine's signed list agree, so
# a stand-in for api.github.com cannot get a changed file signed. The main
# release first gets the provider install scripts from the Connect module, with
# the version in their names: they replace themselves only with a copy the
# release's signed SHA256SUMS lists. If the list cannot be signed, the run
# stops here, says why, and the draft is not published.
builder_sums_publish () {
    local dir="$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/builder-sums" script_path script
    if [ ! "$1" ]; then
        for script_path in "${provider_release_scripts[@]}"; do
            script="${script_path:t}"
            github_release_upload "${script%.*}-${EXTERNAL_WARP_VERSION}.${script##*.}" "$script_path"
        done
    fi
    if ! builder_sums_sign "$dir"; then
        builder_message "error: \`v${EXTERNAL_WARP_VERSION}\` is not published: the build machine could not sign its list of files (BUILDER-SHA256SUMS): $builder_sums_problem"
        exit 1
    fi
    github_release_upload BUILDER-SHA256SUMS "$dir/BUILDER-SHA256SUMS"
    github_release_upload BUILDER-SHA256SUMS.sigs "$dir/BUILDER-SHA256SUMS.sigs"
}

# Stable SDK package assets are staged for a later stable release, not shipped
# by this nightly. github_release_upload runs unchanged in a subshell, where a
# refused reconciliation, a failed upload or a VirusTotal verdict exits only the
# subshell: the asset stays off the release, the warning says so, and the
# nightly goes on. A published asset keeps its row in the release body table.
# The subshell sees VIRUSTOTAL_QUOTA_EXCEEDED, so it skips VirusTotal once an
# earlier scan tripped the quota, but its own scans never set it for the run.
# An optional third argument names the kind of asset in the warning.
github_release_upload_staged () {
    local rows result label=${3:-stable SDK package asset}
    rows=$(
        release_failure_hint () { : ; }
        VIRUSTOTAL_ARTIFACTS=()
        github_release_upload "$1" "$2" >&2 &&
            print -rl -- "${VIRUSTOTAL_ARTIFACTS[@]}"
    )
    result=$?
    if (( result != 0 )); then
        builder_message "warning: $label \`$1\` was not attached to \`${EXTERNAL_WARP_VERSION}\` (exit $result); the nightly continues without it"
        return 0
    fi
    VIRUSTOTAL_ARTIFACTS+=(${(f)rows})
}

# virustotal analysis is best-effort context for the release notes: a
# malicious/suspicious VERDICT is fatal (virustotal_verify exits), but failing
# to GET a verdict — api quota (429 QuotaExceededError), transport errors, or
# analysis latency — must not block the release. Once the quota trips, later
# artifacts skip the scan entirely instead of each burning the retry window.
VIRUSTOTAL_QUOTA_EXCEEDED=""

# virustotal_curl ARGS...: one VirusTotal request through BUILD_CURL, with a
# connect timeout and a stall abort, so a dead connection cannot hang the
# release (2026-12-11); the GETs add a --max-time of their own, the upload
# does not, as a large file can be slow and still be moving. A network
# failure is tried twice more, 10 seconds apart. The output and status are
# then the last attempt's, for the callers' existing handling; an HTTP error
# is not tried again.
virustotal_curl () {
    local output attempt
    local -i curl_status
    for attempt in 1 2 3; do
        output=$("${BUILD_CURL[@]}" --connect-timeout 30 --speed-limit 1024 --speed-time 120 "$@")
        curl_status=$?
        case $curl_status in
            5|6|7|16|18|28|35|52|55|56|92) ;;
            *) break ;;
        esac
        if (( attempt < 3 )); then
            print -u2 -- "virustotal request failed (curl transport error $curl_status); trying again in 10s ($attempt/3)"
            sleep 10
        fi
    done
    print -r -- "$output"
    return $curl_status
}

virustotal () {
    SHA256=`shasum -a 256 "$2" | awk '{ print $1 }'`

    if [ "$VIRUSTOTAL_API_KEY" ] && [ ! "$VIRUSTOTAL_QUOTA_EXCEEDED" ]; then
        VIRUSTOTAL_PREPARE_UPLOAD=`virustotal_curl \
            --max-time 60 \
            -H 'Accept: application/json' \
            -H "x-apikey: $VIRUSTOTAL_API_KEY" \
            https://www.virustotal.com/api/v3/files/upload_url`
        VIRUSTOTAL_UPLOAD_URL=`echo "$VIRUSTOTAL_PREPARE_UPLOAD" | jq -r .data`
        if [ ! "$VIRUSTOTAL_UPLOAD_URL" ] || [ "$VIRUSTOTAL_UPLOAD_URL" = "null" ]; then
            virustotal_unavailable "$1" "prepare upload failed ($VIRUSTOTAL_PREPARE_UPLOAD)"
            return
        fi
        VIRUSTOTAL_UPLOAD=`virustotal_curl \
            -X POST \
            -H 'Accept: application/json' \
            -H 'Content-Type: multipart/form-data' \
            -H "x-apikey: $VIRUSTOTAL_API_KEY" \
            "$VIRUSTOTAL_UPLOAD_URL" \
            -F "file=@$2"`
        VIRUSTOTAL_ID=`echo "$VIRUSTOTAL_UPLOAD" | jq -r .data.id`
        # FIXME if the same file is uploaded multiple times, the VIRUSTOTAL_ID will need to be pulled from a different field (fix)
        if [ ! "$VIRUSTOTAL_ID" ] || [ "$VIRUSTOTAL_ID" = "null" ]; then
            virustotal_unavailable "$1" "upload failed ($VIRUSTOTAL_UPLOAD)"
            return
        fi
        echo "virustotal analysis https://www.virustotal.com/gui/file/$SHA256"
        if virustotal_verify "$1" "$VIRUSTOTAL_ID"; then
            VIRUSTOTAL_ARTIFACTS+=("|[$1](https://github.com/urnetwork/build/releases/download/v${EXTERNAL_WARP_VERSION}/$1)|\`$SHA256\`|[ok](https://www.virustotal.com/gui/file/$SHA256)|")
        else
            virustotal_unavailable "$1" "no verdict"
        fi
    else
        VIRUSTOTAL_ARTIFACTS+=("|[$1](https://github.com/urnetwork/build/releases/download/v${EXTERNAL_WARP_VERSION}/$1)|\`$SHA256\`|not submitted|")
    fi
}

virustotal_unavailable () {
    builder_message "warning: virustotal $2 for $1; continuing without a verdict. Build will continue."
    VIRUSTOTAL_ARTIFACTS+=("|[$1](https://github.com/urnetwork/build/releases/download/v${EXTERNAL_WARP_VERSION}/$1)|\`$SHA256\`|not analyzed|")
}

virustotal_verify () {
    # the polls below take about 15 minutes; this bounds them when each
    # request is slow too
    local deadline=$(( SECONDS + 1200 ))
    for i in {0..90}; do
        if (( SECONDS >= deadline )); then
            echo "virustotal analysis $1 ($2) gave no verdict within 20 minutes"
            return 1
        fi
        VIRUSTOTAL_ANALYSIS=`virustotal_curl \
            --max-time 60 \
            -H 'Accept: application/json' \
            -H "x-apikey: $VIRUSTOTAL_API_KEY" \
            "https://www.virustotal.com/api/v3/analyses/$2"`
        VIRUSTOTAL_ANALYSIS_STATUS=`echo "$VIRUSTOTAL_ANALYSIS" | jq -r .data.attributes.status`
        if [ "$VIRUSTOTAL_ANALYSIS_STATUS" = "completed" ]; then
            VIRUSTOTAL_ANALYSIS_STATS=`echo "$VIRUSTOTAL_ANALYSIS" | jq -r .data.attributes.stats`
            if [ "$VIRUSTOTAL_ANALYSIS_STATS" != "" ]; then
                if [ `echo "$VIRUSTOTAL_ANALYSIS_STATS" | jq '[.malicious, .suspicious] | add'` = 0 ]; then
                    echo "virustotal analysis $1 ok ($VIRUSTOTAL_ANALYSIS_STATS)"
                    return
                else
                    builder_message "virustotal analysis $1 failed: \`\`\`$VIRUSTOTAL_ANALYSIS_STATS\`\`\`"
                    exit 1
                fi
            else
                echo "virustotal analysis $1 complete, waiting for stats ($VIRUSTOTAL_ANALYSIS_STATUS) ..."
            fi
        elif [ "$VIRUSTOTAL_ANALYSIS_STATUS" = "null" ]; then
            echo "virustotal analysis $1 ($2) unknown result ($VIRUSTOTAL_ANALYSIS) ..."
            # quota exhaustion never resolves within this run; stop retrying
            # here and skip the scan for every later artifact
            if echo "$VIRUSTOTAL_ANALYSIS" | grep -q QuotaExceededError; then
                VIRUSTOTAL_QUOTA_EXCEEDED=1
                return 1
            fi
        else
            echo "virustotal analysis $1 waiting for result ($VIRUSTOTAL_ANALYSIS_STATUS) ..."
        fi
        sleep 10
    done
    # no verdict is a warning (the caller records "not analyzed"); only a
    # malicious/suspicious verdict above is fatal
    return 1
}

github_create_release () {
    python3 "$BUILD_HOME/all/release-publication.py" finalized "$GITHUB_RELEASE_ID" "$EXTERNAL_WARP_VERSION"
    local finalized_status=$?
    if (( finalized_status == 10 )); then return 0; fi
    if (( finalized_status != 0 )); then exit "$finalized_status"; fi
    # the signed list of this machine's files, before anything is published
    builder_sums_publish "$1"
    # every file checked above is still on the draft, unchanged
    python3 "$BUILD_HOME/all/release-publication.py" published "$GITHUB_RELEASE_ID"
    error_trap 'verify the files of the github release'
    if [ "$1" ]; then
        PRE_RELEASE=true
        HEADER="This is an architecture-specific release of v${EXTERNAL_WARP_VERSION%?}0"
    else
        PRE_RELEASE=false
        HEADER="\"$(shuf -n 1 $BUILD_HOME/all/release-color.txt) $(shuf -n 1 $BUILD_HOME/all/release-texture.txt) $(shuf -n 1 $BUILD_HOME/all/release-mineral.txt)\""
    fi

    RELEASE_BODY="v${EXTERNAL_WARP_VERSION}

${HEADER}

|Asset|SHA256|VirusTotal analysis|
|--------|------|------------------|"
    for a in $VIRUSTOTAL_ARTIFACTS; do
        RELEASE_BODY="$RELEASE_BODY
$a"
    done

    # The github APK is F-Droid's too and goes without the compiler of Go apps (go_apps_unpack). It has a signing key of its
    # own, so Android puts neither it nor the Play one over the other.
    local android_apk="\`com.bringyour.network-${EXTERNAL_WARP_VERSION}.apk\`"
    if [ "$1" ]; then android_apk="the app in this release"; fi
    RELEASE_BODY="$RELEASE_BODY

On Android, ${android_apk} can't build Go apps, the small programs that you or your agents write in URnetwork. The version from Google Play can. The two can't replace each other: to change, you have to remove the app first, and what is stored only on that phone is then gone. An export of your storage, made before that, can be restored in the other app with your 12 words. Burner, Bot and Storage open there after three days."

    # THE FULL CHANGELOG, and this is the only place it goes.
    #
    # Every commit in every submodule since the previous release, grouped by
    # component, with bodies and links -- the thing that cannot fit in the
    # 500-character store note. The GitHub release body is where it belongs: it
    # is the artifact Obtainium users and anyone following releases already read,
    # and it is public, unlike mmm/ur.io.
    #
    # BASE RELEASE ONLY ($1 is set for the +2/+3 architecture-specific releases).
    # Those are the same release re-tagged per ABI -- their body already says so
    # -- and repeating tens of kilobytes three times is noise that would also
    # triple the exposure to the size limit below.
    #
    # THAT LIMIT IS A RELEASE-LOSING ONE, which is why it is checked rather than
    # assumed. The API answers 422 "body is too long (maximum is 125000
    # characters)", $BUILD_CURL carries --fail-with-body so any HTTP >= 400 exits
    # non-zero, and the error_trap below then exits the run -- AFTER every artifact
    # has already been uploaded. changelog.py budgets itself to 120000 by default;
    # this re-checks against what the header and the VirusTotal table actually
    # took, and drops the section with a warning rather than risking the release.
    #
    # The static changelog (the localizations release note) is the first thing
    # in the full changelog and in the short view, so it leads this section.
    # BUILD_URIO_CHANGELOG=0 turns the generated changelog off, and then the full
    # changelog file holds the static changelog alone: the elif below puts it in
    # the body as it is, with nothing to link to or fold. The ur.io website
    # consumes separately maintained metadata. BUILD_RELEASE_BODY_CHANGELOG=
    # remains the narrower switch that omits this release-body section either
    # way (see README). `-1`, not `:-1`: the switch is "set it empty", and `:-`
    # would treat empty as unset and turn the section back on.
    if [ ! "$1" ] && [ "${BUILD_URIO_CHANGELOG:-1}" = 1 ] && [ "${BUILD_RELEASE_BODY_CHANGELOG-1}" ] && [ -s "$BUILD_CHANGELOG_FULL" ]; then
        RELEASE_CHANGELOG=`cat "$BUILD_CHANGELOG_FULL"`
        # THE LINK FIRST, and it resolves because of ordering, not luck: the
        # `git add . && git commit && git_tag` on $BUILD_HOME above ran before
        # github_create_draft_release(), so v${EXTERNAL_WARP_VERSION} already
        # exists and already contains changelogs/. Pinned to the tag rather than
        # to a branch so the link keeps showing THIS release's changelog forever.
        RELEASE_BODY="$RELEASE_BODY

---

Full changelog: [changelogs/${BUILD_NOTES_PREFIX}_Full.md](https://github.com/urnetwork/build/blob/v${EXTERNAL_WARP_VERSION}/changelogs/${BUILD_NOTES_PREFIX}_Full.md) -- every commit in every component since the previous release. Per-store notes for Play, App Store Connect, Partner Center and AppStream are in [that same directory](https://github.com/urnetwork/build/tree/v${EXTERNAL_WARP_VERSION}/changelogs)."
        # THE SHORT VIEW INLINE, so the body still says something on its own.
        RELEASE_NOTE_SIMPLE="$BUILD_NOTES_DIR/${BUILD_NOTES_PREFIX}_Simple.txt"
        if [ -s "$RELEASE_NOTE_SIMPLE" ]; then
            RELEASE_BODY="$RELEASE_BODY

$(cat "$RELEASE_NOTE_SIMPLE")"
        fi
        # THE FULL TEXT STAYS, FOLDED. ur.io's site changelog is generated by
        # walking these release bodies during separate website maintenance,
        # from a repo this one cannot see, so
        # replacing the text with a link would quietly starve a public website of
        # its content. <details> collapses it in the GitHub UI -- uncluttered to
        # read, still present to scrape. Drop the fold once someone has confirmed
        # what that generator actually reads; BUILD_RELEASE_BODY_CHANGELOG= turns
        # this whole section off in the meantime.
        #
        # THE SIZE CHECK IS STILL A RELEASE-LOSING ONE. The API answers 422 above
        # 125000 characters and $BUILD_CURL --fail-with-body would exit the run
        # AFTER every artifact has been uploaded. Now that the link carries the
        # changelog on its own, an over-budget body drops only the fold, and the
        # reader still gets there in one click -- which is what makes dropping it
        # safe rather than lossy.
        if [ $((${#RELEASE_BODY} + ${#RELEASE_CHANGELOG} + 128)) -le 124000 ]; then
            RELEASE_BODY="$RELEASE_BODY

<details><summary>Full changelog</summary>

$RELEASE_CHANGELOG

</details>"
        else
            builder_message "note: the full changelog (${#RELEASE_CHANGELOG} chars) does not fit the release body next to the artifact table, so the body links to it instead of embedding it. Build will continue."
        fi
    elif [ ! "$1" ] && [ "${BUILD_RELEASE_BODY_CHANGELOG-1}" ] && [ -s "$BUILD_CHANGELOG_FULL" ]; then
        RELEASE_CHANGELOG=`cat "$BUILD_CHANGELOG_FULL"`
        # The same release-losing 125000 limit as above, checked the same way.
        if [ $((${#RELEASE_BODY} + ${#RELEASE_CHANGELOG} + 16)) -le 124000 ]; then
            RELEASE_BODY="$RELEASE_BODY

---

$RELEASE_CHANGELOG"
        else
            builder_message "note: the static changelog (${#RELEASE_CHANGELOG} chars) does not fit the release body next to the artifact table; it is in changelogs/${BUILD_NOTES_PREFIX}_Full.md. Build will continue."
        fi
    fi

    GITHUB_RELEASE=`$BUILD_CURL \
        -X PATCH \
        -H 'Accept: application/vnd.github+json' \
        -H 'X-GitHub-Api-Version: 2022-11-28' \
        -H "Authorization: Bearer $GITHUB_API_KEY" \
        "https://api.github.com/repos/urnetwork/build/releases/$GITHUB_RELEASE_ID" \
        -d "{\"tag_name\":\"v${EXTERNAL_WARP_VERSION}\",\"name\":\"v${EXTERNAL_WARP_VERSION}\",\"body\":$(echo -n "$RELEASE_BODY" | jq -Rsa .),\"draft\":false,\"prerelease\":$PRE_RELEASE,\"generate_release_notes\":false}"`
    error_trap 'github patch release'
}


# Build an sn cli command (sn/cli/<pkg>) for the given GOOS/GOARCH targets and
# package the binaries as <binary>.tar.gz under the command's build/ dir. The
# output binary is named <binary>. Version is stamped into `main.Version`: each
# thin cli/ main owns the Version var and hands it to its library at startup, so
# the linker path is immune to the release module fork (main is always "main").
#
# The sn miner is the former connect/provider, so it is built and shipped as the
# old `provider` binary/asset name that a bunch of downstream code still expects
# (the provider install/uninstall scripts, router/edgeos docs).
#
#   sn_cli_release <cli-pkg> <binary> <goos/goarch>...
sn_cli_release () {
    local pkg="$1" binary="$2"
    shift 2
    local src="$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/$pkg"
    local out="$src/build"
    if ! release_build "cli-$pkg" "$out"; then return 0; fi
    rm -rf "$out" || return 1
    local osarch os arch gomips ext
    for osarch in "$@"; do
        os="${osarch%/*}"
        arch="${osarch#*/}"
        gomips=""
        gomips="$(go_mips_softfloat_env "$arch")"
        # `go build -o <file>` writes the name verbatim -- it only appends the
        # platform exe suffix when it derives the name itself (`-o <dir>/`). The
        # binary is renamed here (cli/miner -> provider), so the suffix has to be
        # added by hand or windows ships an extensionless, unrunnable file.
        ext=""
        case "$os" in windows) ext=".exe" ;; esac
        (cd "$src" &&
            env GOEXPERIMENT=greenteagc CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" $gomips \
                go build -trimpath \
                -ldflags "-w -s -X main.Version=${WARP_VERSION}" \
                -o "$out/$os/$arch/$binary$ext" .) || return 1
    done
    (cd "$out" && COPYFILE_DISABLE=1 tar -czf "$binary.tar.gz" */) || return $?
    release_complete "cli-$pkg" "$out"
}


github_create_draft_release


# Keep the exact key-origin candidate across resumes and later promotions. Build it
# before the SDK stage, which owns and can clean sdk/js/wasm. No image reads this
# candidate until its version is named by a signed promotion in mmm.
UR_BROWSER_RELEASES="$WARP_HOME/.release-checkpoints"
UR_BROWSER_OUT="$UR_BROWSER_RELEASES/$EXTERNAL_WARP_VERSION/ur-browser"
if release_build ur-browser "$UR_BROWSER_OUT"; then
    rm -rf "$UR_BROWSER_OUT"
    error_trap 'clean incomplete ur browser release candidate'
    (cd "$WARP_HOME/mmm/mmm" && GOWORK=off make stage-sidecar-candidate \
        SDK_JS_DIR="$BUILD_HOME/sdk/js" SIDECAR_HOST_TABLE="$BUILD_HOME/sidecar${GO_MOD_SUFFIX}/api_hosts_v1.json" \
        SIDECAR_CANDIDATE_DIR="$UR_BROWSER_OUT")
    error_trap 'build ur browser release candidate'
    release_complete ur-browser "$UR_BROWSER_OUT"
fi

if release_build sdk "$BUILD_HOME/sdk/build/android" "$BUILD_HOME/sdk/build/apple" "$BUILD_HOME/sdk/js/build" "$BUILD_HOME/sdk/js/wasm" "$BUILD_HOME/sdk/cgo/build/linux" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"; then
(cd $BUILD_HOME/sdk/build && make)
error_trap 'build sdk'
release_complete sdk "$BUILD_HOME/sdk/build/android" "$BUILD_HOME/sdk/build/apple" "$BUILD_HOME/sdk/js/build" "$BUILD_HOME/sdk/js/wasm" "$BUILD_HOME/sdk/cgo/build/linux" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"
fi
# Each android ABI's libgojni.so, the apple c-archives, the wasm the extension
# builds from, and the linux c abi.
go_link_check "$BUILD_HOME/sdk/build/android/URnetworkSdk.aar" \
    "$BUILD_HOME/sdk/build/apple/URnetworkSdk.xcframework" \
    "$BUILD_HOME/sdk/build/apple/URnetworkExtensionSdk.xcframework" \
    "$BUILD_HOME/sdk/build/apple/URnetworkFillSdk.xcframework" \
    "$BUILD_HOME/sdk/js/wasm" \
    "$BUILD_HOME/sdk/cgo/build/linux"
error_trap 'sdk Go module link check'

sdk_mobile_outputs=("${(@f)$(release_sdk_outputs mobile)}")
error_trap 'resolve sealed mobile SDK output contract'
if release_build sdk-mobile "${sdk_mobile_outputs[@]}"; then
sdk_package_stage mobile
error_trap 'sdk Swift package build and check'
release_complete sdk-mobile "${sdk_mobile_outputs[@]}"
fi

github_release_upload "URnetworkSdk-${EXTERNAL_WARP_VERSION}.aar" "$BUILD_HOME/sdk/build/android/URnetworkSdk.aar"
github_release_upload "URnetworkSdk-sources-${EXTERNAL_WARP_VERSION}.jar" "$BUILD_HOME/sdk/build/android/URnetworkSdk-sources.jar"
github_release_upload "URnetworkSdk-${EXTERNAL_WARP_VERSION}.xcframework.zip" "$BUILD_HOME/sdk/build/apple/URnetworkSdk.xcframework.zip"
github_release_upload "URnetworkSdkJs-${EXTERNAL_WARP_VERSION}.zip" "$BUILD_HOME/sdk/js/build/URnetworkSdkJs.zip"

builder_message "sdk \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# The sn miner is the former connect/provider. Build all three sn cli tools and
# publish them as release artifacts. A bunch of downstream code still expects the
# miner under the old `provider` name -- the provider install/uninstall scripts
# pull a `urnetwork-provider-*.tar.gz` asset and run its `<os>/<arch>/provider`
# binary -- so ship the miner as `provider` for now. Match the old provider's
# full arch matrix so those installers keep working on every target.
sn_cli_release miner provider \
    linux/arm64 linux/arm linux/amd64 linux/386 \
    linux/mips linux/mipsle linux/mips64 linux/mips64le \
    darwin/arm64 darwin/amd64 windows/arm64 windows/amd64
error_trap 'build provider (sn miner)'
go_link_check "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/miner/build"
error_trap 'provider (sn miner) Go module link check'

github_release_upload "urnetwork-provider-${EXTERNAL_WARP_VERSION}.tar.gz" "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/miner/build/provider.tar.gz"

# The same miner binaries packaged for the package managers as
# urnetwork-provider (all/cli-packages.zsh): per-platform archives for
# Homebrew, winget and Chocolatey, and .deb/.rpm for the apt and dnf
# repositories. Never fatal: a failed build leaves them off this nightly, and
# the release program's package-manager channels wait for a nightly that has
# them.
#
# They upload at once, staged: a refused or failed upload warns too. GitHub
# gives the key only so many requests an hour and counts an upload twice. After
# the F-Droid build these packages, the last files and the two per-ABI releases
# would be more than one hour allows, and the run would wait for the next one.
cli_packages_dir="$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/miner/build/packages"
cli_packages=()
if "$BUILD_HOME/all/cli-packages.zsh" "$EXTERNAL_WARP_VERSION" "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/miner/build" \
    "$BUILD_HOME/sn${GO_MOD_SUFFIX}/LICENSE" "$cli_packages_dir"; then
    cli_packages=("$cli_packages_dir/"urnetwork-provider[-_]*(N.))
else
    builder_message "warning: the urnetwork-provider packages for \`${EXTERNAL_WARP_VERSION}\` did not build; the nightly continues without them"
fi

for cli_package in "${cli_packages[@]}"; do
    github_release_upload_staged "$(basename "$cli_package")" "$cli_package" "urnetwork-provider package"
done

builder_message "provider (sn miner) \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


sn_cli_release validator validator \
    darwin/arm64 darwin/amd64 linux/amd64 linux/arm64
error_trap 'build validator'
go_link_check "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/validator/build"
error_trap 'validator Go module link check'

github_release_upload "urnetwork-validator-${EXTERNAL_WARP_VERSION}.tar.gz" "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/validator/build/validator.tar.gz"

builder_message "validator \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# snclaim signs + broadcasts the miner's on-chain claim actions.
sn_cli_release snclaim snclaim \
    darwin/arm64 darwin/amd64 linux/amd64 linux/arm64
error_trap 'build snclaim'
go_link_check "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/snclaim/build"
error_trap 'snclaim Go module link check'

github_release_upload "urnetwork-snclaim-${EXTERNAL_WARP_VERSION}.tar.gz" "$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/snclaim/build/snclaim.tar.gz"

builder_message "snclaim \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


if release_build bringyourctl "$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl/build"; then
(cd $BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl && make)
error_trap 'build bringyourctl'
release_complete bringyourctl "$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl/build"
fi
go_link_check "$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl/build"
error_trap 'bringyourctl Go module link check'


# The operators' control program for the sidecar's data and policies. It is a
# file of this checkout like bringyourctl, not a published one.
if release_build sidecarctl "$BUILD_HOME/server${GO_MOD_SUFFIX}/sidecarctl/build"; then
(cd $BUILD_HOME/server${GO_MOD_SUFFIX}/sidecarctl && make)
error_trap 'build sidecarctl'
release_complete sidecarctl "$BUILD_HOME/server${GO_MOD_SUFFIX}/sidecarctl/build"
fi
go_link_check "$BUILD_HOME/server${GO_MOD_SUFFIX}/sidecarctl/build"
error_trap 'sidecarctl Go module link check'


if release_build proxy-socks "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build"; then
(cd $BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks && make)
error_trap 'build proxy socks'
# The socks Makefile picks the MIPS float variables itself. A hardfloat MIPS
# binary crashes on FPU-less routers, so check what the toolchain recorded.
for proxy_socks_arch in mips mipsle mips64 mips64le; do
    go_mips_require_softfloat "$proxy_socks_arch" "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build/linux/$proxy_socks_arch/socks"
    error_trap "proxy socks $proxy_socks_arch softfloat"
done
release_complete proxy-socks "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build"
fi
for proxy_socks_arch in mips mipsle mips64 mips64le; do
    go_mips_require_softfloat "$proxy_socks_arch" "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build/linux/$proxy_socks_arch/socks"
    error_trap "retained proxy socks $proxy_socks_arch softfloat"
done
go_link_check "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build"
error_trap 'proxy socks Go module link check'

github_release_upload "urnetwork-proxy-socks-${EXTERNAL_WARP_VERSION}.tar.gz" "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/socks/build/proxy-socks.tar.gz"

builder_message "proxy socks \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# URnetwork for OpenWrt (the openwrt repository): the urnetwork daemon and CLI
# for routers, a static Go program for every CPU family OpenWrt runs on, packed
# for both of OpenWrt's package managers, one package per OpenWrt package
# architecture (openwrt/scripts/openwrt-arches.sh):
#   urnetwork_<version>_<arch>.apk   apk, OpenWrt 25.12 and the snapshots
#   urnetwork_<version>_<arch>.ipk   opkg, OpenWrt 24.10
#   urnetwork-openwrt-<version>-linux-<goarch>.tar.gz
#       the binary, LICENSE and NOTICE, which the feed Makefile
#       (openwrt/package/urnetwork) downloads
# openwrt/scripts/build-release.sh packs the .apk files with apk mkpkg in a
# pinned Alpine container, then checks every file (each package's metadata,
# files and modes, the same binary in each, and the arm64 binary starting on
# OpenWrt's own userland in a container) before anything here uploads it.
# The nightly carries one signed bundle. The release program verifies and
# expands it to individual files for OpenWrt releases and the package feed.
openwrt_out="$BUILD_HOME/openwrt/build/release"
openwrt_bundle="$openwrt_out/urnetwork-openwrt-${EXTERNAL_WARP_VERSION}-packages.tar.gz"
if release_build openwrt "$openwrt_out"; then
VERSION="$EXTERNAL_WARP_VERSION" OUT_DIR="$openwrt_out" "$BUILD_HOME/openwrt/scripts/build-release.sh"
error_trap 'build openwrt packages'
openwrt_assets=("$openwrt_out/"urnetwork-openwrt-*-linux-*.tar.gz(N) "$openwrt_out/"urnetwork_*.apk(N) "$openwrt_out/"urnetwork_*.ipk(N))
require_build_artifacts "${openwrt_assets[@]}"
error_trap 'required openwrt packages'
COPYFILE_DISABLE=1 tar --format ustar -C "$openwrt_out" -czf "$openwrt_bundle" -- "${openwrt_assets[@]:t}"
error_trap 'bundle openwrt packages'
release_complete openwrt "$openwrt_out"
fi
go_link_check "$openwrt_out/bin"
error_trap 'openwrt Go module link check'
github_release_upload "${openwrt_bundle:t}" "$openwrt_bundle"

builder_message "openwrt \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"

# (cd $BUILD_HOME/proxy${GO_MOD_SUFFIX}/http && make)
# error_trap 'build proxy http'

# github_release_upload "urnetwork-proxy-http-${EXTERNAL_WARP_VERSION}.tar.gz" "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/http/build/proxy-http.tar.gz"

# builder_message "proxy http \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"

# (cd $BUILD_HOME/proxy${GO_MOD_SUFFIX}/wg && make)
# error_trap 'build proxy wg'

# github_release_upload "urnetwork-proxy-wg-${EXTERNAL_WARP_VERSION}.tar.gz" "$BUILD_HOME/proxy${GO_MOD_SUFFIX}/wg/build/proxy-wg.tar.gz"

# builder_message "proxy wg \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# UR_SKIP_SDK_BUILD: the extension's sync-sdk step uses the sdk wasm `make
# package` built in $BUILD_HOME/sdk/js above instead of rebuilding it, and
# fails if there is none
if release_build extension "$BUILD_HOME/extension/release"; then
(cd $BUILD_HOME/extension && UR_SKIP_SDK_BUILD=1 make)
error_trap 'build extension'
release_complete extension "$BUILD_HOME/extension/release"
fi

github_release_upload "crx-@urnetwork-extension-${EXTENSION_VERSION}.zip" "$BUILD_HOME/extension/release/crx-@urnetwork-extension-${EXTENSION_VERSION}.zip"
github_release_upload "crx-@urnetwork-extension-${EXTENSION_VERSION}-firefox.zip" "$BUILD_HOME/extension/release/crx-@urnetwork-extension-${EXTENSION_VERSION}-firefox.zip"

builder_message "extension \`${EXTENSION_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# the latest macos or xcode messes up the package with the error
#    ITMS-90048: This bundle is invalid - Your archive contains paths that are not allowed: [._Symbols]
# see https://github.com/flutter/flutter/issues/166367
bug_fix_clean_ipa () {
    local entries
    entries=$(unzip -Z1 "$1") || return $?
    if printf '%s\n' "$entries" | grep -Eq '^\._Symbols(/|$)'; then
        zip -d "$1" '._Symbols' '._Symbols/*' || return $?
    else
        echo "No ._Symbols found. Nothing to clean up."
    fi
}

# hdiutil's -srcfolder auto-size leaves too little working space for APFS
# atomic copies: the release has hit ENOSPC inside the image even with ample
# host disk space. Budget from the larger of allocated/apparent source usage
# (sparse/compressed files must not be undercounted), another payload's worth
# of copy-on-write headroom, and 128 MiB for filesystem metadata. Keep a
# 256 MiB floor for small images. Unused space is compressed in the UDZO.
macos_dmg_size_mb () {
    local allocated apparent source_kib size_mb
    allocated=$(du -sk "$1") || return $?
    apparent=$(du -Ask "$1") || return $?
    allocated=${allocated%%[[:space:]]*}
    apparent=${apparent%%[[:space:]]*}
    if [[ "$allocated" != <-> || "$apparent" != <-> ]]; then
        builder_message "error: cannot measure macOS DMG source size: $1" >&2
        return 1
    fi
    source_kib=$allocated
    if (( apparent > source_kib )); then source_kib=$apparent; fi
    size_mb=$(( (2 * source_kib + 1023) / 1024 + 128 ))
    if (( size_mb < 256 )); then size_mb=256; fi
    echo "$size_mb"
}

# macos_notarize_and_staple lives in all/macos-notarize.zsh, which build-ur-macos.sh sources too.
source "$BUILD_HOME/all/macos-notarize.zsh"
error_trap 'load macOS notarization'

# Headless provisioning auth (REMOTEBUILD.md): hand -allowProvisioningUpdates the
# App Store Connect API key explicitly (Xcode 13+) so profile downloads never
# depend on Xcode-account GUI state. altool below discovers the same .p8 by key
# id from these standard directories; when none is found the array stays empty
# and xcodebuild behaves exactly as before. APPLE_API_KEY_P8 keeps the path for
# notarytool (macOS direct download below), which takes the key file explicitly.
XCODEBUILD_AUTH=()
APPLE_API_KEY_P8=""
for d in "$HOME/.private_keys" "$HOME/private_keys" "$HOME/.appstoreconnect/private_keys"; do
    if [ -f "$d/AuthKey_${APPLE_API_KEY}.p8" ]; then
        APPLE_API_KEY_P8="$d/AuthKey_${APPLE_API_KEY}.p8"
        XCODEBUILD_AUTH=(
            -authenticationKeyPath "$APPLE_API_KEY_P8"
            -authenticationKeyID "$APPLE_API_KEY"
            -authenticationKeyIssuerID "$APPLE_API_ISSUER"
        )
        break
    fi
done


# for the iPhone's and both Macs' apps, whose project has the folder
go_apps_pack "$BUILD_HOME/apple/app/goapp"
error_trap 'the Apple apps: the toolchain of Go apps'
# ONNX Runtime, which the check behind Automatic approvals runs on. The project's own package names the library, so
# xcodebuild can't open the project without it. Built from its publisher's source, once a version: the checkout keeps it
"$BUILD_HOME/apple/app/URnetworkSafetyCheck/build.sh"
error_trap 'the Apple apps: ONNX Runtime'
# the engine for local models, from UR_ENGINE_FILES_DIR on the pins of the app's own script; Xcode needs it there as well
"$BUILD_HOME/apple/app/URnetworkLocalEngine/engine.sh"
error_trap 'the Apple apps: the engine for local models'
if release_build ios "$BUILD_HOME/apple/app/build/URnetwork.ipa"; then
(cd $BUILD_HOME/apple/app &&
    rm -f build/URnetwork.ipa &&
    xcodebuild -scheme URnetwork clean &&
    xcodebuild archive -allowProvisioningUpdates $XCODEBUILD_AUTH -workspace app.xcodeproj/project.xcworkspace -config Release -scheme URnetwork -archivePath build.xcarchive -destination generic/platform=iOS UR_PHONE_GO_APPS=$UR_PHONE_GO_APPS &&
    go_apps_in_ios_app build.xcarchive/Products/Applications/URnetwork.app &&
    $BUILD_HOME/sdk/build/check_apple_size.sh \
        --sdk $BUILD_HOME/sdk/build/apple/URnetworkSdk.xcframework \
        --extension-sdk $BUILD_HOME/sdk/build/apple/URnetworkExtensionSdk.xcframework \
        --fill-sdk $BUILD_HOME/sdk/build/apple/URnetworkFillSdk.xcframework \
        --extension build.xcarchive/Products/Applications/URnetwork.app/PlugIns/URnetworkVPN.appex &&
    xcodebuild archive -allowProvisioningUpdates $XCODEBUILD_AUTH -exportArchive -exportOptionsPlist ExportOptions.plist -archivePath build.xcarchive -exportPath build -destination generic/platform=iOS &&
    require_build_artifacts build/URnetwork.ipa &&
    bug_fix_clean_ipa build/URnetwork.ipa &&
    xcrun altool --show-progress --validate-app --file build/URnetwork.ipa -t ios --apiKey $APPLE_API_KEY --apiIssuer $APPLE_API_ISSUER)
error_trap 'ios build and deploy'
release_complete ios "$BUILD_HOME/apple/app/build/URnetwork.ipa"
fi
release_apple_upload ios "$BUILD_HOME/apple/app/build/URnetwork.ipa"
error_trap 'ios App Store Connect upload'

github_release_upload "URnetwork-${EXTERNAL_WARP_VERSION}.ipa" "$BUILD_HOME/apple/app/build/URnetwork.ipa"
builder_message "ios \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


if release_build macos-store "$BUILD_HOME/apple/app/build/URnetwork.pkg"; then
(cd $BUILD_HOME/apple/app &&
    rm -f build/URnetwork.pkg &&
    xcodebuild -scheme URnetwork clean &&
    xcodebuild archive -allowProvisioningUpdates $XCODEBUILD_AUTH -workspace app.xcodeproj/project.xcworkspace -config Release -scheme URnetwork -archivePath build.xcarchive -destination generic/platform=macOS &&
    require_no_ur build.xcarchive/Products/Applications/URnetwork.app &&
    xcodebuild archive -allowProvisioningUpdates $XCODEBUILD_AUTH -exportArchive -exportOptionsPlist ExportOptions.plist -archivePath build.xcarchive -exportPath build -destination generic/platform=macOS &&
    require_build_artifacts build/URnetwork.pkg &&
    xcrun altool --show-progress --validate-app --file build/URnetwork.pkg -t macos --apiKey $APPLE_API_KEY --apiIssuer $APPLE_API_ISSUER)
error_trap 'macos build and deploy'
release_complete macos-store "$BUILD_HOME/apple/app/build/URnetwork.pkg"
fi
release_apple_upload macos "$BUILD_HOME/apple/app/build/URnetwork.pkg"
error_trap 'macos App Store Connect upload'

# The macOS pkg is the Mac App Store export (app-store-connect ExportOptions.plist).
# It is signed for the store only and does not launch when installed directly,
# so it is NOT attached to the GitHub release; the direct download is the
# Developer ID signed + notarized DMG built next (all/macos-release-asset.test.sh).
builder_message "macos \`${EXTERNAL_WARP_VERSION}\` uploaded to App Store Connect"


# =============================================================================
# macOS direct download: the URnetworkDirect scheme (system-extension tunnel,
# Stripe billing; apple/app/ExportOptions-DeveloperID.plist) exported with
# Developer ID, notarized and stapled, wrapped in a DMG that is itself signed,
# notarized and stapled, then Gatekeeper-assessed before it becomes the macOS
# asset of the GitHub release and the ur.io install page. The App Store build
# above is untouched. Signing is MANUAL (ExportOptions-DeveloperID.plist maps
# each bundle id to its Developer ID profile), so the archive/export run
# without -allowProvisioningUpdates and need the "Developer ID Application"
# identity plus the three Developer ID profiles proved at startup
# (macos_developer_id_identity, macos_require_direct_profiles; see the
# provisioning profile note there), and the App Store Connect API key .p8
# (APPLE_API_KEY_P8) for notarytool. Two assets: the stapled app zipped as
# URnetwork-<version>-macos.zip for the app's own updater (apple
# network/Shared/Updater, which fetches it by this exact name and verifies
# GitHub's per-asset sha256 digest), then the DMG for humans. Covered by
# all/macos-direct-release.test.sh and component_required_test.go.

MACOS_DIRECT_DMG="URnetwork-${EXTERNAL_WARP_VERSION}-macos.dmg"
MACOS_DIRECT_ZIP="URnetwork-${EXTERNAL_WARP_VERSION}-macos.zip"
MACOS_DIRECT_IDENTITY=$(macos_developer_id_identity)
error_trap 'macos direct: Developer ID Application identity'
macos_require_direct_profiles "$MACOS_DIRECT_IDENTITY"
error_trap 'macos direct: Developer ID provisioning profiles'

if release_build macos-direct-app "$BUILD_HOME/apple/app/build/direct" "$BUILD_HOME/apple/app/build/$MACOS_DIRECT_ZIP"; then
(cd $BUILD_HOME/apple/app &&
    rm -rf build-direct.xcarchive build/direct build/direct-dmg "build/$MACOS_DIRECT_DMG" "build/$MACOS_DIRECT_ZIP" &&
    xcodebuild -scheme URnetworkDirect clean &&
    xcodebuild archive -workspace app.xcodeproj/project.xcworkspace -config Release -scheme URnetworkDirect -archivePath build-direct.xcarchive -destination generic/platform=macOS &&
    xcodebuild archive -exportArchive -exportOptionsPlist ExportOptions-DeveloperID.plist -archivePath build-direct.xcarchive -exportPath build/direct -destination generic/platform=macOS &&
    require_build_artifacts build/direct/URnetwork.app/Contents/MacOS/URnetwork &&
    require_no_ur build/direct/URnetwork.app &&
    macos_notarize_and_staple build/direct/URnetwork.app)
error_trap 'macos direct build and notarize'

# Updater zip: the stapled, Gatekeeper-assessed app archived with
# --keepParent so it unpacks to URnetwork.app (ditto keeps the staple ticket
# and extended attributes). Assessed here, before anything is published, so a
# rejected app never reaches the release in either form.
(cd $BUILD_HOME/apple/app &&
    spctl --assess --type execute -vv build/direct/URnetwork.app &&
    ditto -c -k --keepParent build/direct/URnetwork.app "build/$MACOS_DIRECT_ZIP" &&
    require_build_artifacts "build/$MACOS_DIRECT_ZIP")
error_trap 'macos direct zip'
release_complete macos-direct-app "$BUILD_HOME/apple/app/build/direct" "$BUILD_HOME/apple/app/build/$MACOS_DIRECT_ZIP"
else
    (cd "$BUILD_HOME/apple/app" && spctl --assess --type execute -vv build/direct/URnetwork.app)
    error_trap 'macos direct retained app verification'
fi
github_release_upload "URnetwork-${EXTERNAL_WARP_VERSION}-macos.zip" "$BUILD_HOME/apple/app/build/$MACOS_DIRECT_ZIP"

# DMG: the stapled app plus an Applications symlink (drag to install; the app
# must run from /Applications to activate its system extension)
if release_build macos-direct-dmg "$BUILD_HOME/apple/app/build/$MACOS_DIRECT_DMG"; then
(cd $BUILD_HOME/apple/app &&
    rm -rf build/direct-dmg "build/$MACOS_DIRECT_DMG" &&
    mkdir -p build/direct-dmg &&
    ditto build/direct/URnetwork.app build/direct-dmg/URnetwork.app &&
    ln -s /Applications build/direct-dmg/Applications &&
    MACOS_DIRECT_DMG_SIZE_MB=$(macos_dmg_size_mb build/direct-dmg) &&
    hdiutil create -size "${MACOS_DIRECT_DMG_SIZE_MB}m" -volname URnetwork -srcfolder build/direct-dmg -ov -format UDZO "build/$MACOS_DIRECT_DMG" &&
    require_build_artifacts "build/$MACOS_DIRECT_DMG" &&
    codesign --force --timestamp --sign "$MACOS_DIRECT_IDENTITY" "build/$MACOS_DIRECT_DMG" &&
    macos_notarize_and_staple "build/$MACOS_DIRECT_DMG" &&
    spctl --assess --type open --context context:primary-signature -vv "build/$MACOS_DIRECT_DMG")
error_trap 'macos direct dmg'
release_complete macos-direct-dmg "$BUILD_HOME/apple/app/build/$MACOS_DIRECT_DMG"
else
    (cd "$BUILD_HOME/apple/app" && spctl --assess --type open --context context:primary-signature -vv "build/$MACOS_DIRECT_DMG")
    error_trap 'macos direct retained dmg verification'
fi
github_release_upload "URnetwork-${EXTERNAL_WARP_VERSION}-macos.dmg" "$BUILD_HOME/apple/app/build/$MACOS_DIRECT_DMG"
builder_message "macos direct download \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# =============================================================================
# Desktop apps: Windows Store (MSI) + Linux (deb + install tarball + rpm + Arch
# package + AppImage + Flatpak).
# See build/DESKTOP_BUILD.md + build/all/{windows,linux}/README.md.
#
# Each platform builds via its own script (all/build-windows.sh,
# all/build-linux.sh). The Windows cgo SDK builds INSIDE the QEMU/HVF ARM Windows
# VM (sdk/cgo via Go + llvm-mingw); the Linux cgo SDK cross-builds natively on
# this macOS host (sdk/cgo via zig). Then the app
# *bundle* is produced LOCALLY on this host via virtualization — the MSI in a
# QEMU/HVF ARM Windows VM (build/all/windows, image built once by setup.sh);
# the Linux artifacts in Docker containers (build/all/linux; per arch TWO
# images, because the halves cannot share one: the daemon builds on Ubuntu
# 22.04, whose glibc 2.35 IS the floor the .deb declares, while the GTK4 GUI
# needs 24.04, the oldest Ubuntu packaging GTK4 — so 22.04 has no GTK at all.
# Each runs meson + the linux repo's packaging scripts, then verify.sh proves
# the artifacts work: the AppImage extracts, bundles its GTK stack without
# falling through to host libraries, and launches under xvfb; the .deb installs,
# creates its group and purges cleanly; the install.sh tarball round-trips; the
# .rpm and the Arch package carry the leg's arch tag. The artifact names are
# normative in linux/MIGRATION.md). The scripts use the local branches as-is
# (the version branches configured above) and inherit BUILD_HOME + the WARP_*
# versions exported above; they can also be re-run standalone after this
# pipeline, e.g. when a flaky VM/container build needs a retry.
#
# Required: both desktop builds are release gates. On failure, stop before
# uploading that platform's stale or partial artifacts.
#
# SUBMISSION/PUBLISHING is manual for now: this pipeline builds the bundles and
# attaches them to the GitHub release; a human submits the MSI to the Microsoft
# Store (Partner Center). Linux has no store — the deb/tarball/rpm/Arch
# package/AppImage/Flatpak ship from the release page. The Linux GUI updates
# itself from the STABLE urnetwork/linux releases
# (linux/app/src/UpdateChecker.cpp), to which a human copies this nightly's
# Linux assets under the same names when it is declared stable; there is no
# zsync channel (GitHub Releases can't serve the multi-range requests zsync
# needs — linux/APPIMAGE.md §11f), so no .zsync is built or uploaded.
# Publishing the .deb to an apt repo and the .rpm to a dnf repo (which
# additionally wants an rpm HEADER signature, not the detached .asc) are manual
# follow-ups.
# =============================================================================

DESKTOP_OUT="${BUILD_OUT:-$BUILD_HOME/out}/desktop"

# What the Linux and Windows apps have beside themselves, made once for the three builds below that pack it.
export UR_HELPER_DIR="$DESKTOP_OUT/helpers"
if release_build app-helpers "$UR_HELPER_DIR"; then
"$BUILD_HOME/all/app-helpers.sh" "$UR_HELPER_DIR" windows/amd64 windows/arm64 linux/amd64 linux/arm64
error_trap 'desktop app helpers'
release_complete app-helpers "$UR_HELPER_DIR"
fi

builder_message "building windows app (cgo sdk + MSI in the local QEMU ARM Windows VM)"
if release_build windows "$DESKTOP_OUT/windows" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkWindows.zip"; then
OUT_DIR="$DESKTOP_OUT/windows" "$BUILD_HOME/all/build-windows.sh"
error_trap 'windows build'
require_windows_artifacts "$DESKTOP_OUT/windows" "$EXTERNAL_WARP_VERSION"
error_trap 'required windows artifacts'
windows_codesign "$DESKTOP_OUT/windows"
error_trap 'windows code signing'
release_complete windows "$DESKTOP_OUT/windows" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkWindows.zip"
fi
require_windows_artifacts "$DESKTOP_OUT/windows" "$EXTERNAL_WARP_VERSION"
error_trap 'retained required windows artifacts'
# The cgo DLLs the VM built and the MSIs package.
go_link_check "$BUILD_HOME/sdk/cgo/build/URnetworkSdkWindows.zip"
error_trap 'windows Go module link check'
github_release_upload "URnetworkSdkWindows-${EXTERNAL_WARP_VERSION}.zip" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkWindows.zip"
for msi in "$DESKTOP_OUT/windows/"*.msi(N); do
    github_release_upload "$(basename "$msi")" "$msi"
done
builder_message "windows \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"

builder_message "building linux app (cgo sdk + deb/install-tarball/rpm/arch on ubuntu 22.04 + AppImage on ubuntu 24.04, each verified in-container; then Flatpak in its dependency-complete Linux container)"
if release_build linux "$DESKTOP_OUT/linux" "$BUILD_HOME/sdk/cgo/build/linux" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"; then
UR_REQUIRE_UNLOCK=true UR_REQUIRE_HELPERS=true UR_REQUIRE_RPM=true UR_REQUIRE_ARCH_PKG=true OUT_DIR="$DESKTOP_OUT/linux" "$BUILD_HOME/all/build-linux.sh"
error_trap 'linux build'
release_complete linux "$DESKTOP_OUT/linux" "$BUILD_HOME/sdk/cgo/build/linux" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"
fi
# The c abi the daemon loads, as rebuilt here and as zipped for the packages.
go_link_check "$BUILD_HOME/sdk/cgo/build/linux" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"
error_trap 'linux Go module link check'
github_release_upload "URnetworkSdkLinux-${EXTERNAL_WARP_VERSION}.zip" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkLinux.zip"

sdk_desktop_outputs=("${(@f)$(release_sdk_outputs desktop)}")
error_trap 'resolve sealed desktop SDK output contract'
if release_build sdk-desktop "${sdk_desktop_outputs[@]}"; then
release_sdk_publication_begin sdk-desktop
error_trap 'reconcile native SDK publication intent'
sdk_package_stage desktop
error_trap 'sdk native package build, check and publish'
release_state effect-complete sdk-desktop
error_trap 'record native SDK publication completion'
release_complete sdk-desktop "${sdk_desktop_outputs[@]}"
fi
# Stable SDK packages: every native registry package (PyPI, NuGet, RubyGems,
# crates.io, Maven, SwiftPM, Conan/vcpkg) built and checked again with
# the app's release version, attached to this nightly and not published.
# factury/release publishes them when this nightly ships as the stable release.
# A language that fails here is reported there; it does not stop the nightly,
# and neither does a refused or failed upload or a VirusTotal verdict (see
# github_release_upload_staged). An sdk without the phase skips it. Its assets
# upload last, just before the release is published (see sdk_stable_uploads).
#
# The phase writes into the nightly's release/assets. The files it adds move
# into this stage's own directory, which the checkpoint retains even when a
# language failed: the loop after this block still publishes only the nightly's
# assets, and a resumed nightly restores the bytes it uploaded instead of
# rebuilding new ones (it does not retry a failed language). The first attempt
# records the nightly's asset names, so a file outside that list is a stable
# file, also when an interrupted attempt left it behind.
sdk_stable_dir="$BUILD_HOME/sdk/packaging/release/stable"
sdk_stable_stage () {
    local assets="$BUILD_HOME/sdk/packaging/release/assets"
    local listing="$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/sdk-stable-nightly-assets.txt"
    local -a nightly
    local asset result
    if [[ ! -f "$listing" ]]; then
        (umask 077; print -rl -- "$assets/"*(N.:t) > "$listing.part" && mv "$listing.part" "$listing") || return $?
    fi
    nightly=("${(@f)$(<"$listing")}")
    rm -rf -- "$sdk_stable_dir" && mkdir -p "$sdk_stable_dir" || return $?
    for asset in "$assets/"*(N.); do
        (( ${nightly[(Ie)${asset:t}]} )) || rm -f -- "$asset" || return $?
    done
    SDK_STABLE_VERSION="$WARP_VERSION_BASE" SDK_RELEASE_TAG="v${EXTERNAL_WARP_VERSION}" \
        go -C "$BUILD_HOME/sdk/packaging" run . release stable
    result=$?
    for asset in "$assets/"*(N.); do
        (( ${nightly[(Ie)${asset:t}]} )) || mv -f -- "$asset" "$sdk_stable_dir/" || return $?
    done
    return $result
}
# The languages that failed and the first line of each one's error, from the
# index the phase writes: one language's fault is not the others'.
sdk_stable_failures () {
    local index="$sdk_stable_dir/URnetworkSdk-stable-${EXTERNAL_WARP_VERSION}.json" failures
    if ! failures=$(jq -er '.languages | to_entries | map(select(.value != "ok") | "\(.key) \(.value | split("\n")[0][:300])") | join("; ")' "$index" 2>/dev/null); then
        failures="the phase ended without its index"
    fi
    print -r -- "${failures:-the index names no failed language}"
}
sdk_stable_uploads=()
if ! grep -qsF 'case "stable":' "$BUILD_HOME/sdk/packaging/release.go"; then
    echo "info: the sdk has no stable release phase (sdk/packaging/release.go); stable SDK packages are not staged for ${EXTERNAL_WARP_VERSION}"
else
    if release_build sdk-stable "$sdk_stable_dir"; then
        sdk_stable_stage ||
            builder_message "warning: not every stable SDK package was staged for \`${EXTERNAL_WARP_VERSION}\`: $(sdk_stable_failures); see factury/release plan"
        sdk_stable_assets=("$sdk_stable_dir/"*(N.L+0))
        if (( ${#sdk_stable_assets} )); then
            release_complete sdk-stable "$sdk_stable_dir"
        fi
    fi
    sdk_stable_uploads=("$sdk_stable_dir/"*(N.))
fi
for sdk_package_asset in "$BUILD_HOME/sdk/packaging/release/assets/"*(N.); do
    github_release_upload "$(basename "$sdk_package_asset")" "$sdk_package_asset"
done

# THE FLATPAK, built in its own Linux container. The release host is macOS, so
# flatpak cannot be a host prerequisite. Dockerfile.flatpak installs flatpak,
# native flatpak-builder, elfutils and their source helpers; the first run also
# installs the GNOME runtime into a persistent Docker volume. The container is
# separate from the daemon/AppImage images because bubblewrap needs nested
# namespaces: only this one receives CAP_SYS_ADMIN/CAP_NET_ADMIN and the
# matching Docker security-policy relaxations. Its source bind mount remains
# read-only.
#
# It runs AFTER build-linux.sh because the manifest vendors the cgo SDK that
# build-linux.sh stages into the tree.
#
# ONE ARCH. flatpak-builder has no cross-compile mode, so this produces a bundle
# for this build machine's architecture (inside the matching Docker platform).
# The other architecture still gets the AppImage and native packages.
#
# This is a release gate now that its toolchain is managed by the build. A real
# Flatpak failure must stop before the uploader silently ships no bundle.
if release_build flatpak "$DESKTOP_OUT/linux"; then
VERSION="${EXTERNAL_WARP_VERSION}" \
LINUX_DIR="$BUILD_HOME/linux" \
OUT_DIR="$DESKTOP_OUT/linux" \
UR_REQUIRE_HELPERS=true \
    bash "$BUILD_HOME/all/linux/build-flatpak.sh"
error_trap 'flatpak build'
require_linux_artifacts "$DESKTOP_OUT/linux" "$EXTERNAL_WARP_VERSION"
error_trap 'required linux artifacts'
release_complete flatpak "$DESKTOP_OUT/linux"
fi
require_linux_artifacts "$DESKTOP_OUT/linux" "$EXTERNAL_WARP_VERSION"
error_trap 'retained required linux artifacts'

# Six artifact types per arch (names normative — linux/MIGRATION.md):
# urnetwork-daemon_<v>_<arch>.deb, urnetwork-daemon-<v>-<arch>.install.tar.gz,
# urnetwork-daemon-<v>.<rpmarch>.rpm, urnetwork-daemon-<v>-<pkgarch>.pkg.tar.zst,
# URnetwork-<v>-<arch>.AppImage, and URnetwork-<v>-<arch>.flatpak (one native
# architecture). Exact selected outputs are required above; (N) avoids literal
# wildcard uploads without allowing missing types to succeed.
#
# A bare *.rpm is safe: nfpm writes binary rpms only, so no .src.rpm can
# appear here. The .sha256/.asc sidecars the packaging scripts write are
# deliberately NOT uploaded, matching the .deb's existing behaviour.
for artifact in "$DESKTOP_OUT/linux/"*.deb(N) \
                "$DESKTOP_OUT/linux/"*.install.tar.gz(N) \
                "$DESKTOP_OUT/linux/"*.rpm(N) \
                "$DESKTOP_OUT/linux/"*.pkg.tar.zst(N) \
                "$DESKTOP_OUT/linux/"*.flatpak(N) \
                "$DESKTOP_OUT/linux/"*.AppImage(N); do
    github_release_upload "$(basename "$artifact")" "$artifact"
done
builder_message "linux \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


go_apps_pack "$BUILD_HOME/android/app/app/goapp/goapp"
error_trap 'the Android app: the toolchain of Go apps'
if release_build android "$BUILD_HOME/android/app/app/build/outputs/apk/play" "$BUILD_HOME/android/app/app/build/outputs/apk/solana_dapp" "$BUILD_HOME/android/app/app/build/outputs/bundle/playRelease"; then
(cd $BUILD_HOME/android/app &&
    ./gradlew clean assemblePlayRelease bundlePlayRelease assembleSolana_dappRelease)
error_trap 'android build'
release_complete android "$BUILD_HOME/android/app/app/build/outputs/apk/play" "$BUILD_HOME/android/app/app/build/outputs/apk/solana_dapp" "$BUILD_HOME/android/app/app/build/outputs/bundle/playRelease"
fi
# Each APK's and the bundle's libgojni.so, as the stores receive them.
go_link_check "$BUILD_HOME/android/app/app/build/outputs/apk/play" \
    "$BUILD_HOME/android/app/app/build/outputs/apk/solana_dapp" \
    "$BUILD_HOME/android/app/app/build/outputs/bundle/playRelease"
error_trap 'android Go module link check'
go_apps_in_apk "$BUILD_HOME/android/app/app/build/outputs/apk/play/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-universal-release.apk" &&
    go_apps_in_apk "$BUILD_HOME/android/app/app/build/outputs/apk/solana_dapp/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-solana_dapp-universal-release.apk"
error_trap 'the Android app holds the toolchain of Go apps'

github_release_upload \
    "com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-release.apk" \
    "$BUILD_HOME/android/app/app/build/outputs/apk/play/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-universal-release.apk"

github_release_upload \
    "com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-release.aab" \
    "$BUILD_HOME/android/app/app/build/outputs/bundle/playRelease/com.bringyour.network-${EXTERNAL_WARP_VERSION}-play-release.aab"

github_release_upload \
    "com.bringyour.network-${EXTERNAL_WARP_VERSION}-solana_dapp-release.apk" \
    "$BUILD_HOME/android/app/app/build/outputs/apk/solana_dapp/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-solana_dapp-universal-release.apk"

if [ "$BUILD_OUT" ]; then
    (mkdir -p "$BUILD_OUT/apk" &&
        find $BUILD_HOME/android/app/app/build/outputs/apk -iname '*.apk' -exec cp {} "$BUILD_OUT/apk" \;)
    error_trap 'android local copy'
fi

# FIXME apple archive and upload to internal testflight
# FIXME android play release to play internal testing

builder_message "android \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


# Github / Ungoogle
# note for F-Droid, the commit of the -ungoogle tag also gets the -fdroid-ready tag,
# but only after the APKs are published (see git_tag_fdroid_ready below)
#
# REMEMBER WHERE THE RELEASE COMMIT IS, because everything below moves the
# android submodule off it and onto a degoogled branch, and the build repo has
# to be put back afterwards. See the restore at the end of this section for why
# that matters.
ANDROID_RELEASE_COMMIT=`cd $BUILD_HOME/android && git rev-parse "refs/tags/v${EXTERNAL_WARP_VERSION}^{commit}"`
error_trap 'android release commit'
if release_build fdroid-source "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/fdroid-source.txt"; then
(cd $BUILD_HOME/android &&
    git checkout -b v${EXTERNAL_WARP_VERSION}-ungoogle)
error_trap 'android prepare ungoogle version branch'
(cd $BUILD_HOME/android &&
    echo -n "
warp.version=$WARP_VERSION_BASE
warp.version_code=$WARP_VERSION_CODE
" > app/local.properties &&
    git add app/local.properties -f &&
    $BUILD_SED -i 's|.*/\* *build: *google *\*/.*|/*ungoogled*/|g' app/app/build.gradle &&
    $BUILD_SED -i 's|.*/\* *build: *google *\*/.*|/*ungoogled*/|g' app/settings.gradle)
error_trap 'android edit ungoogle settings'
(cd $BUILD_HOME/android && 
    git add . && 
    git commit -m "${EXTERNAL_WARP_VERSION}-ungoogle" && 
    git push -u origin v${EXTERNAL_WARP_VERSION}-ungoogle)
error_trap 'android ungoogle push branch'

(cd $BUILD_HOME &&
    git add . &&
    git commit -m "$HOST build ungoogle" &&
    git_push_generated_paths --main-wins android)
error_trap 'push ungoogle branch'
(cd $BUILD_HOME && 
    git tag -a v${EXTERNAL_WARP_VERSION}-ungoogle -m "${EXTERNAL_WARP_VERSION}-ungoogle" && 
    git push origin v${EXTERNAL_WARP_VERSION}-ungoogle)
error_trap 'push ungoogle tag'
release_transition fdroid-prepare
(umask 077; git -C "$BUILD_HOME" rev-parse "refs/tags/v${EXTERNAL_WARP_VERSION}-ungoogle^{commit}" > "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/fdroid-source.txt")
error_trap 'record F-Droid source'
release_complete fdroid-source "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/fdroid-source.txt"
fi

# build in the fdroid server context (all/build-fdroid.sh — uses the ungoogle
# branch state configured above; also runs standalone)
# ideally this should not be required, but there are some small differences in the android artifacts apparently due to build environment (macos/arm versus linux/amd perhaps)
go_apps_unpack
error_trap 'the F-Droid build goes without the toolchain of Go apps'
if release_build fdroid "$BUILD_HOME/android/app/app/build/outputs/apk/github/release"; then
"$BUILD_HOME/all/build-fdroid.sh"
error_trap 'android github build'
release_complete fdroid "$BUILD_HOME/android/app/app/build/outputs/apk/github/release"
fi
# The F-Droid build binds its own libgojni.so (gradle buildSdk), so check it too.
go_link_check "$BUILD_HOME/android/app/app/build/outputs/apk/github/release"
error_trap 'android github Go module link check'
go_apps_in_apk "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-universal-release.apk" none
error_trap 'the github APK goes without the toolchain of Go apps'

# upload github as the "official" apk which lexicograhpically sorts to the front, for release systems like Obtanium
github_release_upload \
    "com.bringyour.network-${EXTERNAL_WARP_VERSION}.apk" \
    "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-universal-release.apk"

# github_release_upload \
#     "com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-universal-release.apk" \
#     "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-universal-release.apk"

# github_release_upload \
#     "com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-armeabi-v7a-release.apk" \
#     "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-armeabi-v7a-release.apk"

# github_release_upload \
#     "com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-arm64-v8a-release.apk" \
#     "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-arm64-v8a-release.apk"

if [ "$BUILD_OUT" ]; then
    (mkdir -p "$BUILD_OUT/apk-github" && 
        find $BUILD_HOME/android/app/app/build/outputs/apk -iname '*.apk' -exec cp {} "$BUILD_OUT/apk-github" \;)
    error_trap 'android github local copy'
fi


# PUT THE ANDROID PIN BACK. Everything the degoogled tree was needed for is
# done: the -ungoogle branch and tag are pushed, build-fdroid.sh has run, and
# the apks are uploaded and copied. What is left is a build repo whose main
# records the degoogled android commit as its submodule pin, and that is not a
# state anybody should inherit.
#
# The degoogled build.gradle comments out every play-services dependency, but
# the play and solana_dapp sources still import GoogleSignIn, LocationServices
# and friends. So main pinned there cannot compile those flavors for anyone
# who builds from it, until the next release moves the pin again. The
# `builder build ungoogle` commit is what leaves it there.
#
# The -ungoogle TAG still points at the degoogled tree, which is the point of
# it: F-Droid builds that commit. This restores only main, to the same commit
# v${EXTERNAL_WARP_VERSION} already records.
#
# THE WORKING TREE IS RESTORED TOO, not just the index. The next run opens with
# `git diff --quiet && git diff --cached --quiet` on $BUILD_HOME (see the pull
# near the top), and a submodule whose checkout disagrees with the recorded pin
# reads as a dirty diff -- which would short-circuit that && chain and abort the
# run at 'pull'. Fixing the pin without the checkout would trade a broken main
# for a broken build host.
if [ "$ANDROID_RELEASE_COMMIT" ]; then
    (cd $BUILD_HOME/android && git checkout "$ANDROID_RELEASE_COMMIT")
    error_trap 'android restore release commit'
    # --quiet is the no-op guard: when the pin already matches (nothing staged),
    # `git commit` would exit non-zero and error_trap would sink a good release.
    (cd $BUILD_HOME &&
        git add android &&
        (git diff --cached --quiet ||
            (git commit -m "${EXTERNAL_WARP_VERSION} restore android pin" &&
                git_push_generated_paths --main-wins android)))
    error_trap 'restore android pin'
    release_transition fdroid-restore
    builder_message "android pin restored to \`${ANDROID_RELEASE_COMMIT}\` (the \`${EXTERNAL_WARP_VERSION}\` release commit); the degoogled tree stays on the \`v${EXTERNAL_WARP_VERSION}-ungoogle\` tag"
else
    builder_message "warning: ANDROID_RELEASE_COMMIT is empty, so main is still pinned to the degoogled android tree, which cannot build the play and solana_dapp flavors until that is corrected."
fi

# Upload releases to testing channels

builder_message "android github \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"

# =============================================================================
# ur, the sidecar's command (DESIGN.md §4.10; REPO-M1-01 to REPO-M1-03).
# all/build-ur.sh builds it for six targets from sidecar/cli and makes the 14
# files of all/ur/artifacts.txt: the notarized ur.app's .tar.gz and .pkg (the
# Installer identity and the `ur Download` profile proved at the start), the
# Linux .tar.gz, .deb, .rpm and .pkg.tar.zst (nfpm in the daemon image
# build-linux.sh built above, then installed on four distributions with no
# network), and the Windows .zip signed in the VM build-windows.sh used. Every
# file is required, and each upload runs VirusTotal.
# =============================================================================

UR_OUT="${BUILD_OUT:-$BUILD_HOME/out}/ur"
ur_commit=$(ur_release_commit)
error_trap 'ur: the sidecar release commit'
if release_build cli-ur "$UR_OUT"; then
rm -rf "$UR_OUT"
UR_APPLICATION_IDENTITY="$MACOS_DIRECT_IDENTITY" UR_INSTALLER_IDENTITY="$UR_INSTALLER_IDENTITY" \
    APPLE_API_KEY_P8="$APPLE_API_KEY_P8" OUT_DIR="$UR_OUT" "$BUILD_HOME/all/build-ur.sh"
error_trap 'ur build'
require_ur_artifacts "$UR_OUT" "$EXTERNAL_WARP_VERSION"
error_trap 'required ur artifacts'
release_complete cli-ur "$UR_OUT"
fi
require_ur_artifacts "$UR_OUT" "$EXTERNAL_WARP_VERSION"
error_trap 'retained required ur artifacts'
for ur_artifact in "${(@f)$(ur_artifact_names "$EXTERNAL_WARP_VERSION")}"; do
    github_release_upload "$ur_artifact" "$UR_OUT/$ur_artifact"
done
ur_browser_files=(index.html loader.js worker.js sidecar.wasm sidecar-store.wasm sidecar-proof.wasm sidecar-tuning.wasm
    sidecar-cloud.wasm cloud-return.html cloud-return.js)
# The program that a browser runs while its storage moves to a plan's hosted storage. A candidate has it only where the
# key origin's allowed-origins.json asks for it (whole_program).
if [[ -e "$UR_BROWSER_OUT/v1/sidecar-whole.wasm" ]]; then
    ur_browser_files+=(sidecar-whole.wasm)
fi
ur_browser_sums=()
for ur_artifact in "${ur_browser_files[@]}"; do
    github_release_upload "$ur_artifact" "$UR_BROWSER_OUT/v1/$ur_artifact"
    ur_browser_sums+=(-also "$ur_artifact=$UR_BROWSER_OUT/v1/$ur_artifact")
done
# The cloud wizard's images, templates and measurements (DESIGN.md §19.11, D-OPS-25; DESIGN-COMPUTE.md D-ENC-22;
# STORAGE-814's T72). The image pipeline in build/cloud/README.md runs on a Linux builder with mkosi. It
# builds the indexer and enclave images twice each from the sidecar commit this release tagged, imports
# them privately into GCP and AWS, measures the enclave image for each machine offered, and writes four files
# into UR_CLOUD_IMAGES. cloud/release-check.zsh holds them to this release's version and sidecar commit and
# prints their names. They go into the sums with -also, so the release's signatures cover the images' digests,
# cloud ids, measurements and the templates. Nothing here is public: ur-cloud-publish.zsh shares the images and
# uploads the templates, from the signed release. A release without them doesn't exist: ur_release_preflight has
# refused it.
ur_cloud_sums=()
# sidecar's root module is in its version directory since its release above
ur_cloud_names=$(zsh "$BUILD_HOME/cloud/release-check.zsh" images "$EXTERNAL_WARP_VERSION" "$ur_commit" "$BUILD_HOME/sidecar/v${GO_MOD_VERSION}" "${UR_CLOUD_IMAGES:-}")
error_trap 'ur cloud images: UR_CLOUD_IMAGES does not hold this release (build/cloud/README.md); fill it, then resume'
for ur_artifact in "${(@f)ur_cloud_names}"; do
    ur_cloud_sums+=(-also "$ur_artifact=$UR_CLOUD_IMAGES/$ur_artifact")
done
# SHA256SUMS over ur's artifacts and ur-release.json (REPO-M3-01), made once
# every artifact is final, since notarization, stapling and Authenticode all
# change the bytes, and uploaded after each artifact's VirusTotal scan. Nothing
# is signed here and nothing waits for a person: this nightly is only the
# source. factury/release's ur-github channel dates ur-release.json, signs the
# sums and publishes the release on github.com/urnetwork/sidecar, the only
# place ur update and install.sh read (owner decision 1149).
UR_SUMS_OUT="${BUILD_OUT:-$BUILD_HOME/out}/ur-sums"
rm -rf "$UR_SUMS_OUT"
ur_uninstall_sums=()
for ur_artifact in uninstall.sh uninstall.ps1; do
    ur_script="$WARP_HOME/mmm/ur.io/astro/public/app/$ur_artifact"
    [[ -s "$ur_script" && ! -L "$ur_script" ]] || { builder_message "missing release file $ur_script"; exit 1; }
    ur_uninstall_sums+=(-also "$ur_artifact=$ur_script")
    github_release_upload "$ur_artifact" "$ur_script"
done
# The list of AI models that the api serves from its mirror (sidecar's DESIGN-COMPUTE.md §6.5): sidecarctl
# serves a list only once a release's signed sums name it.
ur_model_list="$BUILD_HOME/sidecar/v${GO_MOD_VERSION}/infer_manifest.json"
[[ -s "$ur_model_list" ]] || { builder_message "error: sidecar's release has no infer_manifest.json"; exit 1; }
github_release_upload "infer_manifest.json" "$ur_model_list"
(cd "$BUILD_HOME/all" &&
    GOWORK=off GOFLAGS= go run ./ursums -dir "$UR_OUT" -version "$EXTERNAL_WARP_VERSION" -commit "$ur_commit" -table ur/artifacts.txt -o "$UR_SUMS_OUT" "${ur_browser_sums[@]}" "${ur_uninstall_sums[@]}" -also "infer_manifest.json=$ur_model_list" "${ur_cloud_sums[@]}")
error_trap 'ur sums'
for ur_artifact in "${(@f)ur_cloud_names}"; do
    github_release_upload "$ur_artifact" "$UR_CLOUD_IMAGES/$ur_artifact"
done
github_release_upload "ur-release.json" "$UR_SUMS_OUT/ur-release.json"
github_release_upload "SHA256SUMS" "$UR_SUMS_OUT/SHA256SUMS"
builder_message "ur \`${EXTERNAL_WARP_VERSION}\` available - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"

# What this release's ur says to a model, read whole (DESIGN-COMPUTE.md §42.19): the weak harness's prompt
# counted against its 300 words, the digest of each file read and the findings. The report stays with the
# release, which names it. A finding is a question for the bench and stops nothing; a missing report does.
UR_PROMPT_AUDIT="${BUILD_OUT:-$BUILD_HOME/out}/ur-prompt-audit-${EXTERNAL_WARP_VERSION}.json"
rm -f "$UR_PROMPT_AUDIT"
(cd "$BUILD_HOME/sidecar" &&
    GOWORK=off GOFLAGS= make release-audit RELEASE="$EXTERNAL_WARP_VERSION" RELEASE_AUDIT="$UR_PROMPT_AUDIT")
error_trap 'ur prompt audit'
[[ -s "$UR_PROMPT_AUDIT" ]] || { builder_message "error: the prompt audit kept no report of \`${EXTERNAL_WARP_VERSION}\`"; exit 1; }
github_release_upload "ur-prompt-audit-${EXTERNAL_WARP_VERSION}.json" "$UR_PROMPT_AUDIT"
builder_message "ur prompt audit \`${EXTERNAL_WARP_VERSION}\` kept"

# The skill pack, where this release made one, for the release Mac to sign and
# publish. Staged: a refused or failed upload warns, and the next release makes
# the pack again.
for skill_pack in "${BUILD_OUT:-$BUILD_HOME/out}/skill-pack/release-$WARP_VERSION/"urnetwork-skill-pack-*.zip(N); do
    github_release_upload_staged "${skill_pack:t}" "$skill_pack" "skill pack"
done

# The stable SDK package assets go last: every asset of the nightly itself is
# attached and scanned first, so on a quota-limited VirusTotal key the stable
# assets are the ones left without a verdict. They still go before the release
# is published, as a published release takes no new assets.
for sdk_stable_asset in "${sdk_stable_uploads[@]}"; do
    github_release_upload_staged "$(basename "$sdk_stable_asset")" "$sdk_stable_asset"
done

github_create_release


if release_build sdk-public "$BUILD_HOME/sdk/packaging/release/plan.json"; then
release_sdk_publication_begin sdk-public
error_trap 'reconcile public SDK publication intent'
sdk_package_stage public
error_trap 'sdk packages referencing public release assets'
release_state effect-complete sdk-public
error_trap 'record public SDK publication completion'
release_complete sdk-public "$BUILD_HOME/sdk/packaging/release/plan.json"
fi

# create pre-releases for version code variants
# this is needed for reproducible builds
(BASE_EXTERNAL_WARP_VERSION="$EXTERNAL_WARP_VERSION" &&
    WARP_VERSION_CODE=$(($WARP_VERSION_CODE+2))
    EXTERNAL_WARP_VERSION="${WARP_VERSION_BASE}-${WARP_VERSION_CODE}" &&
    github_create_draft_release true &&
    github_release_upload \
        "com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-armeabi-v7a-release.apk" \
        "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${BASE_EXTERNAL_WARP_VERSION}-github-armeabi-v7a-release.apk" &&
    github_create_release true &&
    echo "[1/2]Once this version is released on F-Droid, monitor its build here: https://monitor.f-droid.org/builds/log/com.bringyour.network/$WARP_VERSION_CODE"
)
error_trap 'android github armeabi-v7a reproducible pre-release'

(BASE_EXTERNAL_WARP_VERSION="$EXTERNAL_WARP_VERSION" &&
    WARP_VERSION_CODE=$(($WARP_VERSION_CODE+3))
    EXTERNAL_WARP_VERSION="${WARP_VERSION_BASE}-${WARP_VERSION_CODE}" &&
    github_create_draft_release true &&
    github_release_upload \
        "com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-arm64-v8a-release.apk" \
        "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${BASE_EXTERNAL_WARP_VERSION}-github-arm64-v8a-release.apk" &&
    github_create_release true &&
    echo "[2/2]Once this version is released on F-Droid, monitor its build here: https://monitor.f-droid.org/builds/log/com.bringyour.network/$WARP_VERSION_CODE"
)
error_trap 'android github arm64-v8a reproducible pre-release'

# Every APK F-Droid verifies against is now published (each upload and release
# above exits the run on failure), so mark this version as ready for F-Droid,
# if F-Droid can reproduce those APKs (see fdroid_build_path_check). A version
# it cannot reproduce keeps its releases and gets no -fdroid-ready tag.
if fdroid_build_path_check \
    "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-armeabi-v7a-release.apk" \
    "$BUILD_HOME/android/app/app/build/outputs/apk/github/release/com.bringyour.network-${EXTERNAL_WARP_VERSION}-github-arm64-v8a-release.apk"; then
(cd $BUILD_HOME &&
    git_tag_fdroid_ready)
error_trap 'push fdroid ready tag'
builder_message "android: F-Droid can rebuild \`${EXTERNAL_WARP_VERSION}\` (tag \`v${EXTERNAL_WARP_VERSION}-fdroid-ready\` pushed); F-Droid builds it once the version is released"
else
builder_message "warning: no \`v${EXTERNAL_WARP_VERSION}-fdroid-ready\` tag, so this version can't be released on F-Droid: it could not reproduce these APKs, which were not built at \`${FDROID_BUILD_PATH}\` (errors above). The releases stay published."
fi


# The community provider image, bringyour/community-provider: this release's
# provider, the linux/amd64 and linux/arm64 binaries sn_cli_release built
# above, for the operators who run it in Docker (all/community/provider).
# warpctl names the image after that directory and checks the binaries with
# govulncheck before it publishes, as it does for the service images; they are
# checked here first, so a refusal records no publication intent. The release
# is GitHub's latest by now (published above, before the F-Droid ready tag), so
# promote.sh then moves the tags operators follow (latest, beta-latest and
# g1-latest to g4-latest) to it, in step with the providers that update
# themselves. A refused or failed image leaves the tags on the last image and
# doesn't stop the release.
community_provider_image () {
    local binaries="$BUILD_HOME/sn${GO_MOD_SUFFIX}/cli/miner/build"
    local receipt="$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-community-provider.json"
    local arch report
    if release_build image-community-provider "$receipt"; then
        for arch in amd64 arm64; do
            # Keep each scan report in the private checkpoint, outside the sealed source.
            report=$(mktemp "${receipt%/*}/govulncheck-community-provider-$arch.XXXXXXXX") || return $?
            if ! govulncheck -mode=binary "$binaries/linux/$arch/provider" > "$report" 2>&1; then
                builder_message "warning: govulncheck rejected the linux/$arch provider for the community provider image:\n$(grep -E '^Vulnerability #|Found in:|Fixed in:' "$report")"
                return 1
            fi
        done
        release_image_publication_begin community-provider community-provider || return $?
        (cd $BUILD_HOME && PROVIDER_BINARIES="$binaries" warpctl build community all/community/provider/Makefile) || return $?
        release_image_publication_complete community-provider community-provider || return $?
        release_complete image-community-provider "$receipt"
    fi
    release_image_receipt community-provider community-provider >/dev/null || return $?
    "$BUILD_HOME/all/community/provider/promote.sh" "$EXTERNAL_WARP_VERSION"
}
if [ "$BUILD_ENV" = main ]; then
    if community_provider_image; then
        builder_message "community provider image \`${EXTERNAL_WARP_VERSION}\` published: bringyour/community-provider latest, beta-latest and g1-latest to g4-latest"
    else
        builder_message "warning: community provider image \`${EXTERNAL_WARP_VERSION}\` not published (errors above); its tags stay on the last image. Build will continue."
    fi
fi


# Warp services


# The config-updater image carries this release's config, so on the deploy
# path it is built after the Brevo template export below has written its
# template ids into config/main/onboarding.yml, not here with the other
# services (built here, the release's config predated that commit).
#
# --config_restart=no: the rollout redeploys every block it can, so each block
# takes the new config together with its new service version instead of
# restarting for the config first. warp/config-updater/Makefile writes
# config-updater.yml into the config version, and warpctl's run worker
# (holdConfigVersion, run.go) then restarts no running block for it, whatever
# its service version: a block that --only-older skips, such as a newer
# hand-deployed build, takes the config at its next deploy. A block already on
# exactly this release's version (its deploy landed before the config reached
# its host) restarts once for it, as before. A run that skips deployment builds
# the image now, for a rollout run later by hand.
build_config_updater () {
    if release_build image-config-updater "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-config-updater.json"; then
    release_image_publication_begin config-updater
    error_trap 'verify unpublished config-updater image'
    (cd $BUILD_HOME && warpctl build $BUILD_ENV warp/config-updater/Makefile --config_restart=no)
    error_trap 'warpctl build config-updater'
    release_image_publication_complete config-updater
    error_trap 'record config-updater image digest'
    release_complete image-config-updater "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-config-updater.json"
    fi
    release_image_receipt config-updater
    error_trap 'verify retained config-updater image digest'
    builder_message "service config-updater \`${EXTERNAL_WARP_VERSION}\` available"
}
if [ "$WARP_SKIP_DEPLOY" != "" ]; then
    build_config_updater
fi

if release_build image-grafana "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-grafana.json"; then
release_image_publication_begin grafana
error_trap 'verify unpublished grafana image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV warp/grafana/Makefile)
error_trap 'warpctl build grafana'
release_image_publication_complete grafana
error_trap 'record grafana image digest'
release_complete image-grafana "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-grafana.json"
fi
release_image_receipt grafana
error_trap 'verify retained grafana image digest'
builder_message "service grafana \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-lb "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-lb.json"; then
release_image_publication_begin lb
error_trap 'verify unpublished lb image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV warp/lb/Makefile)
error_trap 'warpctl build lb'
release_image_publication_complete lb
error_trap 'record lb image digest'
release_complete image-lb "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-lb.json"
fi
release_image_receipt lb
error_trap 'verify retained lb image digest'
builder_message "service lb \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-taskworker "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-taskworker.json"; then
release_image_publication_begin taskworker
error_trap 'verify unpublished taskworker image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/taskworker/Makefile)
error_trap 'warpctl build taskworker'
release_image_publication_complete taskworker
error_trap 'record taskworker image digest'
release_complete image-taskworker "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-taskworker.json"
fi
release_image_receipt taskworker
error_trap 'verify retained taskworker image digest'
builder_message "service taskworker \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-api "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-api.json"; then
release_image_publication_begin api
error_trap 'verify unpublished api image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/api/Makefile)
error_trap 'warpctl build api'
release_image_publication_complete api
error_trap 'record api image digest'
release_complete image-api "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-api.json"
fi
release_image_receipt api
error_trap 'verify retained api image digest'
builder_message "service api \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-connect "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-connect.json"; then
release_image_publication_begin connect
error_trap 'verify unpublished connect image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/connect/Makefile)
error_trap 'warpctl build connect'
release_image_publication_complete connect
error_trap 'record connect image digest'
release_complete image-connect "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-connect.json"
fi
release_image_receipt connect
error_trap 'verify retained connect image digest'
builder_message "service connect \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-mcp "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mcp.json"; then
release_image_publication_begin mcp
error_trap 'verify unpublished mcp image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/mcp/Makefile)
error_trap 'warpctl build mcp'
release_image_publication_complete mcp
error_trap 'record mcp image digest'
release_complete image-mcp "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mcp.json"
fi
release_image_receipt mcp
error_trap 'verify retained mcp image digest'
builder_message "service mcp \`${EXTERNAL_WARP_VERSION}\` available"

# The sidecar's evs engine (EVS1-M2-21, OPS-M2-03): server/cli/evs, a block of its own with no Postgres
# (DESIGN §19.4), which joins the rollout's staged waves with its fragment in
# warp/services/sidecar-blocks/evs.yml. gkm joins the same way, its image below (KEYS-M2-17).
if release_build image-evs "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-evs.json"; then
release_image_publication_begin evs
error_trap 'verify unpublished evs image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/evs/Makefile)
error_trap 'warpctl build evs'
release_image_publication_complete evs
error_trap 'record evs image digest'
release_complete image-evs "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-evs.json"
fi
release_image_receipt evs
error_trap 'verify retained evs image digest'
builder_message "service evs \`${EXTERNAL_WARP_VERSION}\` available"

# The sidecar's gkm engine (KEYS-M2-17, D-OPS-2): server/cli/gkm, its own service from v0, with no
# Postgres, its fragment warp/services/sidecar-blocks/gkm.yml.
if release_build image-gkm "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-gkm.json"; then
release_image_publication_begin gkm
error_trap 'verify unpublished gkm image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/gkm/Makefile)
error_trap 'warpctl build gkm'
release_image_publication_complete gkm
error_trap 'record gkm image digest'
release_complete image-gkm "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-gkm.json"
fi
release_image_receipt gkm
error_trap 'verify retained gkm image digest'
builder_message "service gkm \`${EXTERNAL_WARP_VERSION}\` available"

# The sidecar's dns engine (DNS-M5-18): the API role's image from server/cli/dns. The zone's edge role,
# dnsedge, ships in connect's image since owner decision 808, and each edge host's signer (owner decision
# 809) is server/cli/dnssigner's one image, published under every dnssigner-<host> service the env's
# services.yml runs, which `warpctl ls config-services` lists (QD-1458's eleventh answer), as manager's is
# under app: warpctl names an image after its Makefile's directory, and the bare name dnssigner is no
# service. dns joins the rollout's staged waves; the signers deploy host by host in its single pass, the NS
# hosts' last (the rollout's dns_signer_services and its DNS_NS_SIGNERS).
if release_build image-dns "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-dns.json"; then
release_image_publication_begin dns
error_trap 'verify unpublished dns image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/dns/Makefile)
error_trap 'warpctl build dns'
release_image_publication_complete dns
error_trap 'record dns image digest'
release_complete image-dns "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-dns.json"
fi
release_image_receipt dns
error_trap 'verify retained dns image digest'
builder_message "service dns \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-dnssigner "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-dnssigner.json"; then
release_image_publication_begin dnssigner
error_trap 'verify unpublished dnssigner image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/dnssigner/Makefile)
error_trap 'warpctl build dnssigner'
release_image_publication_complete dnssigner
error_trap 'record dnssigner image digest'
release_complete image-dnssigner "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-dnssigner.json"
fi
release_image_receipt dnssigner
error_trap 'verify retained dnssigner image digest'
builder_message "service dnssigner \`${EXTERNAL_WARP_VERSION}\` available"

# One import a signer service, each checkpointed under its own name, before the rollout deploys it.
dns_signer_config_services="$(cd $BUILD_HOME && warpctl ls config-services $BUILD_ENV)"
error_trap 'list the dns signers in services.yml'
for dns_signer_service in ${(f)dns_signer_config_services}; do
[[ "$dns_signer_service" == dnssigner-?* ]] || continue
if release_build "image-$dns_signer_service" "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-$dns_signer_service.json"; then
release_image_publication_begin "$dns_signer_service"
error_trap "verify unpublished $dns_signer_service image"
(cd $BUILD_HOME && warpctl import $BUILD_ENV "bringyour/${BUILD_ENV}-dnssigner:${EXTERNAL_WARP_VERSION}" --service_name="$dns_signer_service")
error_trap "warpctl import dnssigner image as $dns_signer_service"
release_image_publication_complete "$dns_signer_service"
error_trap "record $dns_signer_service image digest"
release_complete "image-$dns_signer_service" "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-$dns_signer_service.json"
fi
release_image_receipt "$dns_signer_service"
error_trap "verify retained $dns_signer_service image digest"
builder_message "service $dns_signer_service \`${EXTERNAL_WARP_VERSION}\` available"
done

# The sidecar's M5 and M7 edges (OPS-M5-03, OPS-M7-01; DESIGN §19.4): sockets (SOCK-M5-08), tlsedge
# (TLS-M5-11), mxedge's router (MAIL-M7-19) from server/cli/mxedge and its platform listener (MAIL-M5-04)
# from server/cli/mxedge-platform, the same main with its own role, each a service with its fragment in
# warp/services/sidecar-blocks/.
if release_build image-sockets "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-sockets.json"; then
release_image_publication_begin sockets
error_trap 'verify unpublished sockets image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/sockets/Makefile)
error_trap 'warpctl build sockets'
release_image_publication_complete sockets
error_trap 'record sockets image digest'
release_complete image-sockets "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-sockets.json"
fi
release_image_receipt sockets
error_trap 'verify retained sockets image digest'
builder_message "service sockets \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-tlsedge "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-tlsedge.json"; then
release_image_publication_begin tlsedge
error_trap 'verify unpublished tlsedge image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/tlsedge/Makefile)
error_trap 'warpctl build tlsedge'
release_image_publication_complete tlsedge
error_trap 'record tlsedge image digest'
release_complete image-tlsedge "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-tlsedge.json"
fi
release_image_receipt tlsedge
error_trap 'verify retained tlsedge image digest'
builder_message "service tlsedge \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-mxedge "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mxedge.json"; then
release_image_publication_begin mxedge
error_trap 'verify unpublished mxedge image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/mxedge/Makefile)
error_trap 'warpctl build mxedge'
release_image_publication_complete mxedge
error_trap 'record mxedge image digest'
release_complete image-mxedge "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mxedge.json"
fi
release_image_receipt mxedge
error_trap 'verify retained mxedge image digest'
builder_message "service mxedge \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-mxedge-platform "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mxedge-platform.json"; then
release_image_publication_begin mxedge-platform
error_trap 'verify unpublished mxedge-platform image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/mxedge-platform/Makefile)
error_trap 'warpctl build mxedge-platform'
release_image_publication_complete mxedge-platform
error_trap 'record mxedge-platform image digest'
release_complete image-mxedge-platform "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mxedge-platform.json"
fi
release_image_receipt mxedge-platform
error_trap 'verify retained mxedge-platform image digest'
builder_message "service mxedge-platform \`${EXTERNAL_WARP_VERSION}\` available"

# The sidecar's outbound mail edge (SMTP-M9-20, OPS-M9-01; DESIGN §19.4, D-OPS-11): server/cli/smtpedge, one
# unexposed block on each sending host, its fragment warp/services/sidecar-blocks/smtpedge.yml. It deploys in
# one pass, with the services no lb status route reads.
if release_build image-smtpedge "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-smtpedge.json"; then
release_image_publication_begin smtpedge
error_trap 'verify unpublished smtpedge image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/smtpedge/Makefile)
error_trap 'warpctl build smtpedge'
# The block runs as uid 65532 and dials with SO_MARK, so its binary carries cap_net_admin=ep as a file capability
# (QD-1066, owner decision 597; DESIGN §19.4). Read it back out of each published platform, as a host's docker
# unpacks the image, and refuse the image without it, which would otherwise fail only at the first marked dial.
(cd "$BUILD_HOME/server${GO_MOD_SUFFIX}/cli/smtpedge" &&
    GOWORK=off GOFLAGS= go run ./filecap/cmd check-image "bringyour/${BUILD_ENV}-smtpedge:${EXTERNAL_WARP_VERSION}")
error_trap 'smtpedge image file capability'
release_image_publication_complete smtpedge
error_trap 'record smtpedge image digest'
release_complete image-smtpedge "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-smtpedge.json"
fi
release_image_receipt smtpedge
error_trap 'verify retained smtpedge image digest'
builder_message "service smtpedge \`${EXTERNAL_WARP_VERSION}\` available"

# The sidecar's compute services (sidecar DESIGN-COMPUTE.md §14.2, D-CSRV-1): server/cli/compute, the broker, which
# joins the rollout's staged waves with its fragment warp/services/sidecar-blocks/compute.yml, and
# server/cli/searchsigner, the search payer's signer on two hosts of its own, which a release deploys only where
# services.yml runs it.
if release_build image-compute "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-compute.json"; then
release_image_publication_begin compute
error_trap 'verify unpublished compute image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/compute/Makefile)
error_trap 'warpctl build compute'
release_image_publication_complete compute
error_trap 'record compute image digest'
release_complete image-compute "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-compute.json"
fi
release_image_receipt compute
error_trap 'verify retained compute image digest'
builder_message "service compute \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-searchsigner "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-searchsigner.json"; then
release_image_publication_begin searchsigner
error_trap 'verify unpublished searchsigner image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/searchsigner/Makefile)
error_trap 'warpctl build searchsigner'
release_image_publication_complete searchsigner
error_trap 'record searchsigner image digest'
release_complete image-searchsigner "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-searchsigner.json"
fi
release_image_receipt searchsigner
error_trap 'verify retained searchsigner image digest'
builder_message "service searchsigner \`${EXTERNAL_WARP_VERSION}\` available"

# The support conversation's service (sidecar DESIGN-COMPUTE.md §28.10): server/feedbackhost, whose recipe is
# server/cli/feedback, since warpctl names an image after its Makefile's directory. Its fragment is
# warp/services/sidecar-blocks/feedback.yml, and a release deploys it only where services.yml runs it.
if release_build image-feedback "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-feedback.json"; then
release_image_publication_begin feedback
error_trap 'verify unpublished feedback image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/feedback/Makefile)
error_trap 'warpctl build feedback'
release_image_publication_complete feedback
error_trap 'record feedback image digest'
release_complete image-feedback "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-feedback.json"
fi
release_image_receipt feedback
error_trap 'verify retained feedback image digest'
builder_message "service feedback \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-gossip "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-gossip.json"; then
release_image_publication_begin gossip
error_trap 'verify unpublished gossip image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/gossip/Makefile)
error_trap 'warpctl build gossip'
release_image_publication_complete gossip
error_trap 'record gossip image digest'
release_complete image-gossip "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-gossip.json"
fi
release_image_receipt gossip
error_trap 'verify retained gossip image digest'
builder_message "service gossip \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-proxy "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-proxy.json"; then
release_image_publication_begin proxy
error_trap 'verify unpublished proxy image'
(cd $BUILD_HOME && warpctl build $BUILD_ENV server${GO_MOD_SUFFIX}/cli/proxy/Makefile)
error_trap 'warpctl build proxy'
release_image_publication_complete proxy
error_trap 'record proxy image digest'
release_complete image-proxy "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-proxy.json"
fi
release_image_receipt proxy
error_trap 'verify retained proxy image digest'
builder_message "service proxy \`${EXTERNAL_WARP_VERSION}\` available"

nginx_image_work=$(nginx_release_workspace)
error_trap 'prepare nginx image workspace'

if release_build image-web "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-web.json"; then
release_image_publication_begin web
error_trap 'verify unpublished web image'
(cd $BUILD_HOME && GOWORK="$nginx_image_work" URNETWORK_ROOT="$BUILD_HOME" WEB_BUILD_CHECKS=0 warpctl build $BUILD_ENV web/web/Makefile)
error_trap 'warpctl build web'
release_image_publication_complete web
error_trap 'record web image digest'
release_complete image-web "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-web.json"
fi
release_image_receipt web
error_trap 'verify retained web image digest'
builder_message "service web \`${EXTERNAL_WARP_VERSION}\` available"

# The mmm service is the nginx front for the sites whose source lives in mmm
# (mmm/mmm/PLAN.md). It builds from the checked and sealed mmm checkout above,
# and warpctl names an image after its Makefile's directory,
# so this publishes the service mmm. Its workspace pins the release's Warp.
# mmm's Makefile and ur.io's astro build read WEB_BUILD_CHECKS by that
# name. Preserve the network snapshot generated and checked by the candidate
# build, then committed and sealed above: live refresh here would change a
# pinned input after hours of artifact work, just before image publication.
if release_build image-mmm "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mmm.json" "$WARP_HOME/mmm/mmm/build/linux" "$WARP_HOME/mmm/mmm/build/darwin"; then
# ur.io and sidecar.ur.io serve files of ur's newest signed release on
# github.com/urnetwork/sidecar, so the one before this build's. This sidecar's
# own ur fetches and checks it; the image checks the local files again.
(cd "$WARP_HOME/mmm/mmm" && make fetch-promoted-sidecar \
    SIDECAR_RELEASES="$UR_BROWSER_RELEASES" SIDECAR_CLI_DIR="$BUILD_HOME/sidecar/cli")
error_trap 'prepare promoted ur browser assets'
release_image_publication_begin mmm
error_trap 'verify unpublished mmm image'
(cd $BUILD_HOME && GOWORK="$nginx_image_work" SIDECAR_RELEASES="$UR_BROWSER_RELEASES" URNETWORK_ROOT="$BUILD_HOME" WEB_BUILD_CHECKS=0 UR_PRESERVE_NETWORK_STATS=1 warpctl build $BUILD_ENV "$WARP_HOME/mmm/mmm/Makefile")
error_trap 'warpctl build mmm'
release_verify_mmm
error_trap 'verify four MMM binaries use release Warp and version'
release_image_publication_complete mmm
error_trap 'record mmm image digest'
release_complete image-mmm "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-mmm.json" "$WARP_HOME/mmm/mmm/build/linux" "$WARP_HOME/mmm/mmm/build/darwin"
fi
release_verify_mmm
error_trap 'verify retained four MMM release binaries'
release_image_receipt mmm
error_trap 'verify retained mmm image digest'
builder_message "service mmm \`${EXTERNAL_WARP_VERSION}\` available"

if release_build image-manager "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-manager.json"; then
release_image_publication_begin manager
error_trap 'verify unpublished manager image'
(cd $BUILD_HOME && GOWORK="$nginx_image_work" warpctl build $BUILD_ENV web/manager/Makefile)
error_trap 'warpctl build web/manager'
release_image_publication_complete manager
error_trap 'record manager image digest'
release_complete image-manager "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-manager.json"
fi
release_image_receipt manager
error_trap 'verify retained manager image digest'
builder_message "service web/manager \`${EXTERNAL_WARP_VERSION}\` available"
rm -rf "${nginx_image_work:h}"

# The manager source directory supplies the deployed `app` service.  warpctl
# derives an image name from the Makefile directory, so explicitly publish the
# same verified multi-architecture image under the service name used by the
# rollout configuration.
if release_build image-app "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-app.json"; then
release_image_publication_begin app
error_trap 'verify unpublished app image'
(cd $BUILD_HOME && warpctl import $BUILD_ENV "bringyour/${BUILD_ENV}-manager:${EXTERNAL_WARP_VERSION}" --service_name=app)
error_trap 'warpctl import manager image as app'
release_image_publication_complete app
error_trap 'record app image digest'
release_complete image-app "$WARP_HOME/.release-checkpoints/$EXTERNAL_WARP_VERSION/image-app.json"
fi
release_image_receipt app
error_trap 'verify retained app image digest'
builder_message "service app \`${EXTERNAL_WARP_VERSION}\` available"

builder_message "release \`${EXTERNAL_WARP_VERSION}\` complete - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"


if [ "$WARP_SKIP_DEPLOY" = "" ]; then
    # Apply the exact Server release's schema and Grafana definitions before
    # any service can start that release. The LAN runner selects the builder
    # host's us-fmt settings, so these commands reach Main directly rather than
    # depending on a developer's loopback SSH forwards. Point it at the binary
    # already built from server/v<major> above; executing source from another
    # checkout would break the release/version invariant.
    BUILD_HOST_GOOS=$(go env GOOS)
    error_trap 'resolve build host Go OS for Main pre-deploy'
    BUILD_HOST_GOARCH=$(go env GOARCH)
    error_trap 'resolve build host Go architecture for Main pre-deploy'
    MAIN_BRINGYOURCTL_DIR="$BUILD_HOME/server${GO_MOD_SUFFIX}/bringyourctl"
    MAIN_BRINGYOURCTL_BINARY="$MAIN_BRINGYOURCTL_DIR/build/$BUILD_HOST_GOOS/$BUILD_HOST_GOARCH/bringyourctl"

    # No Main migration, and so no rollout, inside the SN25 epoch close
    # freeze: from four hours before a settlement epoch's boundary until the
    # ended epoch's root is committed (epoch-freeze.zsh; the rollout's own
    # promotions check it again). Before the preflight, which a long wait
    # would leave stale.
    source "$BUILD_HOME/all/epoch-freeze.zsh"
    error_trap 'load epoch freeze'
    epoch_freeze_gate 'Main db migrate' close
    error_trap 'SN25 epoch freeze before the Main migration'

    release_preflight "$MAIN_BRINGYOURCTL_DIR" "$MAIN_BRINGYOURCTL_BINARY" future
    error_trap 'dynamic preflight immediately before Main mutations'

    # A hold that came while the release was built (release-hold.zsh); the
    # rollout reads it again before each promotion.
    release_hold_check 'Main db migrate'
    error_trap 'release hold before the Main migration'

    BRINGYOURCTL_BINARY="$MAIN_BRINGYOURCTL_BINARY" \
        retry_lock_timeout "$MAIN_BRINGYOURCTL_DIR/run-main-lan.sh" db migrate
    error_trap 'Main database migration before service rollout'

    BRINGYOURCTL_BINARY="$MAIN_BRINGYOURCTL_BINARY" \
        "$MAIN_BRINGYOURCTL_DIR/run-main-lan.sh" grafana load-defaults
    error_trap 'Main Grafana defaults before service rollout'

    # Export the release's onboarding email templates to Brevo and record their
    # template ids in config/main/onboarding.yml before the services that send
    # them roll out. build.sh renders mmm/onboarding/templates per locale from
    # the localizations store, creates or updates each Brevo transactional
    # template by name (idempotent, no sends), and write-config merges the ids
    # into the brevo block of the config file. The key comes from
    # $WARP_HOME/vault/main/brevo.yml; the builder host's IPs must be on the
    # Brevo account's authorised-IP list.
    (cd $WARP_HOME/mmm/onboarding &&
        npm ci --silent &&
        URNETWORK_ROOT="$BUILD_HOME" ./build.sh upload &&
        URNETWORK_ROOT="$BUILD_HOME" ./build.sh write-config --config "$WARP_HOME/config/main/onboarding.yml")
    error_trap 'onboarding email templates export to Brevo'
    (cd $WARP_HOME/config &&
        git add -- main/onboarding.yml &&
        if ! git diff --cached --quiet -- main/onboarding.yml; then
            git commit -m "${EXTERNAL_WARP_VERSION} onboarding email templates" -- main/onboarding.yml &&
            git_push_generated_paths main/onboarding.yml
        fi)
    error_trap 'onboarding templates config push'
    release_transition onboarding

    # The re-engagement program's templates, the same way
    # (mmm/reengagement/build.sh renders mmm/reengagement/templates with the
    # shared shell and lib, upload creates or updates them by name, no sends;
    # write-config merges the ids into config/main/reengagement.yml). Upload
    # refuses while any key is still a draft. The program sends nothing until
    # reengagement.yml says `enabled: true`. Skipped while the config has no
    # reengagement.yml, so this step can merge before the config does.
    if [ -f "$WARP_HOME/config/main/reengagement.yml" ]; then
        (cd $WARP_HOME/mmm/reengagement &&
            URNETWORK_ROOT="$BUILD_HOME" ./build.sh upload &&
            URNETWORK_ROOT="$BUILD_HOME" ./build.sh write-config --config "$WARP_HOME/config/main/reengagement.yml")
        error_trap 're-engagement email templates export to Brevo'
        (cd $WARP_HOME/config &&
            git add -- main/reengagement.yml &&
            if ! git diff --cached --quiet -- main/reengagement.yml; then
                git commit -m "${EXTERNAL_WARP_VERSION} re-engagement email templates" -- main/reengagement.yml &&
                git_push_generated_paths main/reengagement.yml
            fi)
        error_trap 're-engagement templates config push'
        release_transition reengagement
    fi

    # the release's config, template ids included (see build_config_updater)
    build_config_updater

    release_preflight "$MAIN_BRINGYOURCTL_DIR" "$MAIN_BRINGYOURCTL_BINARY" images
    error_trap 'dynamic preflight immediately before service promotion'

    # BUILD_HOME is the build repository root (set from this script's parent
    # above), so the rollout implementation is directly under all/.
    # Its deploy commands use --timeout 0 to promote versions without waiting
    # for convergence; rollout samples and stage waits still run between waves.
    # Every promotion but config-updater's first waits for the SN25 validator
    # to be idle (the validator-idle gate in deploy-rollout.zsh); a gate that
    # cannot open gives up after 80 minutes with a warning.
    source "$BUILD_HOME/all/deploy-rollout.zsh"
    error_trap 'load warp service rollout'
    warp_rollout
    error_trap 'warp service rollout'

    # Purge Cloudflare's 5-minute HTML edge cache for ur.io and ur.xyz once the
    # new blocks have had time to converge. Never fails the release.
    source "$BUILD_HOME/all/cache-purge.zsh"
    error_trap 'load cache purge'
    cf_cache_purge
fi

builder_message "Build all \`${EXTERNAL_WARP_VERSION}\` ... done! Enjoy :) - https://github.com/urnetwork/build/releases/tag/v${EXTERNAL_WARP_VERSION}"
