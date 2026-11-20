#Requires -Version 5.1
<#
.SYNOPSIS
  Destroys the run's VM and its differencing disk, then proves both are gone.

.DESCRIPTION
  Order is fixed: Stop-VM (with -TurnOff after the grace period) ->
  Remove-VM -Force -> Remove-Item of the differencing disk -> verify both are
  absent -> print key=value evidence. The script never targets a wildcard, a
  configured switch or another VM: the name is checked against the derivation
  pattern and the notes must carry ctftutor.executor=1, this run_id and
  backend=linux_vm. A VM with foreign notes is refused and left untouched.

.PARAMETER VMName
  Pre-derived VM name.
.PARAMETER RunID
  Run identity that the VM notes must carry.
.PARAMETER Workspace
  Absolute run workspace directory.
.PARAMETER WorkspaceRoot
  Absolute registered workspace root that must contain Workspace.
.PARAMETER DiffVhdPath
  Absolute differencing disk path inside the run workspace.
.PARAMETER GraceSeconds
  Maximum wait for a graceful guest shutdown before turning the VM off.

.OUTPUTS
  vm_name, run_id, vm_state=absent, diff_disk, diff_disk_state=absent,
  backend=linux_vm as key=value lines.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$VMName,
  [Parameter(Mandatory = $true)][string]$RunID,
  [Parameter(Mandatory = $true)][string]$Workspace,
  [Parameter(Mandatory = $true)][string]$WorkspaceRoot,
  [Parameter(Mandatory = $true)][string]$DiffVhdPath,
  [Parameter(Mandatory = $true)][int]$GraceSeconds
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

Assert-VMName -VMName $VMName
Assert-VMRunID -RunID $RunID
$fullWorkspace = Assert-UnderRoot -Root $WorkspaceRoot -Path $Workspace -What 'run workspace'
$fullDiff = Assert-DiffDiskPath -Workspace $fullWorkspace -WorkspaceRoot $WorkspaceRoot -DiffVhdPath $DiffVhdPath
if ($GraceSeconds -lt 1 -or $GraceSeconds -gt 600) {
  throw ('refused: grace period out of range: ' + $GraceSeconds)
}

# Ownership gate first: a foreign or unrelated VM is never stopped or removed.
$vm = Get-OwnedVM -VMName $VMName -RunID $RunID
if ($null -ne $vm) {
  [void](Stop-OwnedVM -VMName $VMName -GraceSeconds $GraceSeconds)
  Remove-VM -Name $VMName -Force -ErrorAction Stop
}

$diffState = 'absent'
if (Test-Path -LiteralPath $fullDiff) {
  Remove-Item -LiteralPath $fullDiff -Force -ErrorAction Stop
  $diffState = 'removed'
}
$diskDir = [System.IO.Path]::GetDirectoryName($fullDiff)
if (Test-Path -LiteralPath $diskDir -PathType Container) {
  $left = @(Get-ChildItem -LiteralPath $diskDir -Force -ErrorAction Stop)
  if ($left.Count -eq 0) { Remove-Item -LiteralPath $diskDir -Force -ErrorAction SilentlyContinue }
}

# Verify instead of trusting the delete calls.
$remaining = Get-VMOrNull -VMName $VMName
if ($null -ne $remaining) {
  throw ('refused: VM ' + $VMName + ' still exists after Remove-VM')
}
if (Test-Path -LiteralPath $fullDiff) {
  throw ('refused: differencing disk still exists after removal: ' + $DiffVhdPath)
}

Write-Output ('vm_name=' + $VMName)
Write-Output ('run_id=' + $RunID)
Write-Output 'vm_state=absent'
Write-Output ('diff_disk=' + $DiffDiskRelative)
Write-Output 'diff_disk_state=absent'
Write-Output ('diff_disk_removed=' + $diffState)
Write-Output ('backend=' + $BackendNoteValue)
exit 0
