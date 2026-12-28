# What an x64 build guest needs in place of the ARM64 one: applied by linux-kvm.sh to the unattended install, provision.ps1
# and smoke-test.ps1. The guest still builds both the x64 and the arm64 MSI.
s/processorArchitecture="arm64"/processorArchitecture="amd64"/
s/'ARM64' } | Select-Object -First 1 | % { pnputil/'w11.amd64' } | Select-Object -First 1 | % { pnputil/
s/-Architecture arm64 -InstallDir/-Architecture x64 -InstallDir/
s/git-arm64\.exe/git-x64.exe/
s/Git-2\.47\.1-arm64\.exe/Git-2.47.1-64-bit.exe/
s/windows-arm64\.zip/windows-amd64.zip/
s/-ucrt-aarch64/-ucrt-x86_64/g
s,windows/arm64,windows/amd64,g
# The sdk of the sidecar line needs Go 1.27.5. Nothing to do once provision.ps1's own pin is that or later.
s/^\$goVersion = "1\.27\.4"$/$goVersion = "1.27.5"/
