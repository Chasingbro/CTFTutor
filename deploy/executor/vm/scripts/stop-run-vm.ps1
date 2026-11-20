#Requires -Version 5.1
<#
.SYNOPSIS
  Stops the run's VM: graceful shutdown, then -TurnOff after the grace period.

.DESCRIPTION
  Verifies the ownership notes before touching the VM. If the VM is already
  gone the script reports vm_state=absent and exits 0, so repeated stops are
  idempotent. A VM whose notes do not belong to this run is never stopped.

.PARAMETER VMName
  Pre-derived VM name.
.PARAMETER RunID
  Run identity that the VM notes must carry.
.PARAMETER GraceSeconds
  Maximum wait for a graceful guest shutdown before turning the VM off.

.OUTPUTS
  vm_name, run_id, vm_state as key=value lines.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$VMName,
  [Parameter(Mandatory = $true)][string]$RunID,
  [Parameter(Mandatory = $true)][int]$GraceSeconds
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

Assert-VMName -VMName $VMName
Assert-VMRunID -RunID $RunID
if ($GraceSeconds -lt 1 -or $GraceSeconds -gt 600) {
  throw ('refused: grace period out of range: ' + $GraceSeconds)
}

$vm = Get-OwnedVM -VMName $VMName -RunID $RunID
if ($null -eq $vm) {
  Write-Output ('vm_name=' + $VMName)
  Write-Output ('run_id=' + $RunID)
  Write-Output 'vm_state=absent'
  exit 0
}

$state = Stop-OwnedVM -VMName $VMName -GraceSeconds $GraceSeconds
Write-Output ('vm_name=' + $VMName)
Write-Output ('run_id=' + $RunID)
Write-Output ('vm_state=' + $state)
exit 0
