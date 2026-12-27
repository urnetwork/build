# engine-check.ps1 [-From <folder>] [-Model gemma-4-e4b] : does the release's local engine run on this computer, and how fast? It
# lies in the folder that build/all/engine-check.sh makes, and writes engine-check-windows-<arch>.txt beside itself: yes or no
# first. ur-engine.exe runs in the AppContainer that it ships with, so a yes covers that too.
#
#   powershell -ExecutionPolicy Bypass -File engine-check.ps1
#
# exit: 0 yes; 1 no
#
# SPDX-License-Identifier: MPL-2.0
param(
  # a folder with the engine's archive and the model's file, in place of the download
  [string]$From = "",
  [string]$Model = "gemma-4-e2b"
)
$ErrorActionPreference = "Stop"

# the computer's own, also where this PowerShell is an x64 one on ARM
$machine = "HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment"
$arch = switch ((Get-ItemProperty $machine).PROCESSOR_ARCHITECTURE) {
  "ARM64" { "arm64" }
  "AMD64" { "amd64" }
  default { throw "no engine is built for a $_ Windows" }
}
$programs = Join-Path $PSScriptRoot "windows\$arch"
$out = Join-Path $PSScriptRoot "engine-check-windows-$arch.txt"
if (Test-Path $out) { Remove-Item $out -Force }

$arguments = @("-engine", (Join-Path $programs "ur-engine.exe"), "-out", $out, "-model", $Model)
if ($From) { $arguments += @("-from", $From) }
Write-Host ">>> windows/$arch"
# the progress comes on stderr, which "Stop" would take for a failure
$ErrorActionPreference = "Continue"
& (Join-Path $programs "enginecheck.exe") @arguments
$code = $LASTEXITCODE
# a crash writes nothing, and is a no
if (-not (Test-Path $out)) {
  Set-Content -Path $out -Value "no: the check ended with $code"
  Get-Content $out
  if ($code -eq 0) { $code = 1 }
}
Write-Host ">>> $out"
exit $code
