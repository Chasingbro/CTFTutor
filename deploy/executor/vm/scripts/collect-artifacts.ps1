#Requires -Version 5.1
<#
.SYNOPSIS
  Inventories the run's artifacts as relative names plus sha256 digests.

.DESCRIPTION
  The guest-to-host transfer itself belongs to the restricted run channel (U6);
  this script is the export gate the manager calls afterwards. It verifies the
  VM still exists and carries this run's notes, then walks only the run's
  artifact directory: reparse points, names with whitespace, paths that leave
  the directory and totals above MaxBytes are refused instead of silently
  dropped. Only relative POSIX names and digests are printed, never host paths.

.PARAMETER VMName
  Pre-derived VM name.
.PARAMETER RunID
  Run identity that the VM notes must carry.
.PARAMETER ArtifactDir
  Absolute artifact directory inside the run workspace.
.PARAMETER WorkspaceRoot
  Absolute registered workspace root that must contain ArtifactDir.
.PARAMETER MaxBytes
  Artifact budget for this run; exceeding it is an error, not a truncation.

.OUTPUTS
  artifact=<relative name> sha256=<64 hex> bytes=<n> per file, then
  artifact_count and artifact_bytes. Exit 0 unless refused.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$VMName,
  [Parameter(Mandatory = $true)][string]$RunID,
  [Parameter(Mandatory = $true)][string]$ArtifactDir,
  [Parameter(Mandatory = $true)][string]$WorkspaceRoot,
  [Parameter(Mandatory = $true)][long]$MaxBytes
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

Assert-VMName -VMName $VMName
Assert-VMRunID -RunID $RunID
if ($MaxBytes -le 0) { throw ('refused: artifact budget must be positive: ' + $MaxBytes) }

$vm = Get-OwnedVM -VMName $VMName -RunID $RunID
if ($null -eq $vm) { throw ('refused: VM ' + $VMName + ' does not exist') }

$fullDir = Assert-UnderRoot -Root $WorkspaceRoot -Path $ArtifactDir -What 'artifact directory'
if (-not (Test-Path -LiteralPath $fullDir -PathType Container)) {
  Write-Output 'artifact_count=0'
  Write-Output 'artifact_bytes=0'
  exit 0
}

$prefix = $fullDir.TrimEnd('\', '/') + [System.IO.Path]::DirectorySeparatorChar
$total = [long]0
$count = 0

foreach ($file in @(Get-ChildItem -LiteralPath $fullDir -Recurse -File -Force -ErrorAction Stop)) {
  $full = [System.IO.Path]::GetFullPath($file.FullName)
  if (-not $full.StartsWith($prefix, [System.StringComparison]::OrdinalIgnoreCase)) {
    throw ('refused: artifact escapes the artifact directory: ' + $file.Name)
  }
  if (($file.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) {
    throw ('refused: artifact is a reparse point: ' + $file.Name)
  }
  $parent = $file.Directory
  while ($null -ne $parent -and $parent.FullName.Length -ge $prefix.Length) {
    if (($parent.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) {
      throw ('refused: artifact directory is a reparse point: ' + $parent.Name)
    }
    $parent = $parent.Parent
  }
  $relative = $full.Substring($prefix.Length).Replace('\', '/')
  if ($relative -match '\s') {
    throw ('refused: artifact name contains whitespace: ' + $relative)
  }
  $total += $file.Length
  if ($total -gt $MaxBytes) {
    [Console]::Error.WriteLine('artifact budget exceeded: ' + $total + ' > ' + $MaxBytes)
    exit 4
  }
  $digest = (Get-FileHash -LiteralPath $full -Algorithm SHA256 -ErrorAction Stop).Hash.ToLowerInvariant()
  Write-Output ('artifact=' + $relative + ' sha256=' + $digest + ' bytes=' + $file.Length)
  $count++
}

Write-Output ('artifact_count=' + $count)
Write-Output ('artifact_bytes=' + $total)
exit 0
