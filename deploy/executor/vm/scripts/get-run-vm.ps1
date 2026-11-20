#Requires -Version 5.1
<#
.SYNOPSIS
  Reports one run's VM state and ownership notes, or lists executor-owned VMs.

.DESCRIPTION
  Read-only. With -ListOwned it enumerates only VMs whose notes carry
  ctftutor.executor=1, which the manager uses to detect residue after a failed
  create. The normal mode never treats a missing VM as a failure: it reports
  exists=false so callers can decide whether absence is acceptable.

.PARAMETER VMName
  Pre-derived VM name (required unless -ListOwned).
.PARAMETER RunID
  Run identity expected in the notes; reported, not enforced here.
.PARAMETER ListOwned
  List executor-owned VMs instead of one VM's state.

.OUTPUTS
  vm_name, exists, vm_state, notes_executor, notes_run_id, notes_backend, or
  owned_vm_count plus vm=<name> run_id=<id> lines.
#>
[CmdletBinding()]
param(
  [string]$VMName = '',
  [string]$RunID = '',
  [switch]$ListOwned
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

if ($ListOwned) {
  $owned = New-Object System.Collections.ArrayList
  foreach ($candidate in @(Get-VM -ErrorAction Stop)) {
    $notes = Convert-NotesToMap -Notes $candidate.Notes
    if ($notes[$ExecutorNoteKey] -eq $ExecutorNoteValue) {
      [void]$owned.Add('vm=' + $candidate.Name + ' run_id=' + $notes[$RunIDNoteKey])
    }
  }
  Write-Output ('owned_vm_count=' + $owned.Count)
  foreach ($line in $owned) { Write-Output $line }
  exit 0
}

Assert-VMName -VMName $VMName
$vm = Get-VMOrNull -VMName $VMName
Write-Output ('vm_name=' + $VMName)
if ($null -eq $vm) {
  Write-Output 'exists=false'
  Write-Output 'vm_state=absent'
  exit 0
}

$notes = Convert-NotesToMap -Notes $vm.Notes
Write-Output 'exists=true'
Write-Output ('vm_state=' + $vm.State.ToString().ToLowerInvariant())
Write-Output ('notes_executor=' + $notes[$ExecutorNoteKey])
Write-Output ('notes_run_id=' + $notes[$RunIDNoteKey])
Write-Output ('notes_backend=' + $notes[$BackendNoteKey])
exit 0
