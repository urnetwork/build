# Signs ur.exe, ur-engine.exe, the local engine's helper, and ur-tun-helper.exe, which opens ur tun's tunnel, for
# amd64 and arm64 on the build VM (DESIGN.md §4.10, §17.11.1; REPO-M1-03; DESIGN-COMPUTE §6.5; INFER-M11-05): Authenticode with the certificate
# behind URN_SIGN_THUMBPRINT, SHA-256 with an RFC 3161 timestamp, as windows/app/build.ps1 signs its
# binaries, then signtool verify /pa /all.
# The engine's .dll files beside them were signed before ur was built, which holds their SHA-256 (CO-274). They are verified
# and never signed here, since a signature changes the file.
# Unlike build.ps1, which skips signing when no thumbprint is set, this throws: signing is the gate
# (owner decision 77), and ur is never released unsigned.
#
# Windows' permission window shows the helper's description as the program's name, with our publisher.
#
#   sign-ur.ps1 -Directory <dir holding the three exes in amd64 and arm64>
#
# SPDX-License-Identifier: MPL-2.0
param(
  [Parameter(Mandatory = $true)][string]$Directory,
  [string]$Thumbprint = $env:URN_SIGN_THUMBPRINT,
  [string]$TimestampUrl = "http://timestamp.digicert.com"
)
$ErrorActionPreference = "Stop"

if (-not $Thumbprint) {
  throw "URN_SIGN_THUMBPRINT names no signing certificate, and ur is never released unsigned (owner decision 77)"
}
$exes = @("amd64\ur.exe", "amd64\ur-engine.exe", "amd64\ur-tun-helper.exe", "arm64\ur.exe", "arm64\ur-engine.exe", "arm64\ur-tun-helper.exe")
$descriptions = @{ "ur.exe" = "URnetwork ur"; "ur-engine.exe" = "URnetwork Model Engine"; "ur-tun-helper.exe" = "URnetwork Tunnel Helper" }
foreach ($name in $exes) {
  $exe = Join-Path $Directory $name
  if (-not (Test-Path $exe)) { throw "no $exe to sign" }
  signtool sign /sha1 $Thumbprint /fd SHA256 /tr $TimestampUrl /td SHA256 /d $descriptions[(Split-Path -Leaf $exe)] $exe
  if ($LASTEXITCODE -ne 0) { throw "signtool sign failed for $exe" }
  signtool verify /pa /all $exe
  if ($LASTEXITCODE -ne 0) { throw "signtool verify failed for $exe" }
}
foreach ($arch in @("amd64", "arm64")) {
  $libraries = @(Get-ChildItem -Path (Join-Path $Directory $arch) -Filter "*.dll" -File)
  if ($libraries.Count -eq 0) { throw "no library of the local engine for $arch" }
  foreach ($library in $libraries) {
    signtool verify /pa /all $library.FullName
    if ($LASTEXITCODE -ne 0) { throw "$($library.FullName) came unsigned: sign it, pin it, and build ur again" }
  }
}
Write-Host "signed and verified ur.exe, ur-engine.exe and ur-tun-helper.exe for amd64 and arm64, and verified the engine's libraries"
