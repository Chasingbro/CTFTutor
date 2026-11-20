#Requires -Version 5.1
<#
.SYNOPSIS
  Reports the sha256 fingerprint of a registered base VHDX.

.DESCRIPTION
  Read-only. The manager compares the reported digest with the policy value
  before it creates a differencing disk, so a stale or replaced base image is
  refused instead of started. Nothing is created, modified or locked
  exclusively.

.PARAMETER LiteralPath
  Absolute path of the base VHDX recorded in the policy.

.OUTPUTS
  exists=true|false and digest=sha256:<64 hex>. Exit code 0 in both cases: the
  caller decides whether a missing base disk blocks the run.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$LiteralPath
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

$full = Resolve-AbsolutePath -Path $LiteralPath
if (-not [System.IO.Path]::GetExtension($full).Equals('.vhdx', [System.StringComparison]::OrdinalIgnoreCase)) {
  throw ('refused: base disk must be a .vhdx file: ' + $LiteralPath)
}
if (-not (Test-Path -LiteralPath $full -PathType Leaf)) {
  Write-Output 'exists=false'
  exit 0
}
$hash = (Get-FileHash -LiteralPath $full -Algorithm SHA256 -ErrorAction Stop).Hash.ToLowerInvariant()
Write-Output 'exists=true'
Write-Output ('digest=sha256:' + $hash)
exit 0
