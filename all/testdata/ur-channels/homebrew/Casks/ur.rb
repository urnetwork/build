# ur's Homebrew cask for macOS (sidecar DESIGN.md §4.10, §4.18), rendered by build/all/ur-channels.zsh
# from a published release's signed SHA256SUMS. It installs the notarized ur.app as the release built
# it, never a bare binary, since ur's restricted entitlements need the bundle's embedded profile
# (D-CORE-12), and links ur, git-remote-ur and git-credential-ur to its executable in Homebrew's bin
# directory. That is not /usr/local/bin on Apple silicon, so harness configs take ur's own absolute path.
cask "ur" do
  arch arm: "arm64", intel: "amd64"

  version "2026.11.6-1234567"
  sha256 arm:   "bbdc8803697bccffefdfeff96786026b2d5a5c929fbd8bd9c0ffd986f7dcc34f",
         intel: "ad6508426da39d002c880fbba4abfc1915c2df22d03bf430bd5338ec44bdcf61"

  url "https://github.com/urnetwork/sidecar/releases/download/v#{version}/ur-#{version}-darwin-#{arch}.tar.gz"
  name "ur"
  desc "Command-line client and git remote helper for the URnetwork sidecar"
  homepage "https://ur.io/app"

  depends_on macos: ">= :monterey"

  binary "ur.app/Contents/MacOS/ur", target: "ur"
  binary "ur.app/Contents/MacOS/ur", target: "git-remote-ur"
  binary "ur.app/Contents/MacOS/ur", target: "git-credential-ur"

  # ur tun's root helper, where a person had ur install it. Not in uninstall, which also runs before each upgrade:
  # ur tun helper remove takes it away, or brew uninstall --zap.
  zap launchctl: "network.ur.tun-helper.*",
      delete:    [
        "/Library/LaunchDaemons/network.ur.tun-helper.*.plist",
        "/Library/PrivilegedHelperTools/network.ur.tun-helper",
        "/var/log/network.ur.tun-helper.*.log",
      ]
end
