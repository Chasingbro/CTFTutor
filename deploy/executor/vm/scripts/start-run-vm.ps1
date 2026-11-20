#Requires -Version 5.1
<#
.SYNOPSIS
  Starts the run's VM and waits for a guest heartbeat.

.DESCRIPTION
  Verifies the ownership notes first, then starts the VM and waits for the
  Hyper-V heartbeat integration service. A readiness timeout is reported as a
  non-zero exit with heartbeat=timeout on stdout; the manager must then treat
  the run as blocked or stopping, never as running.

.PARAMETER VMName
  Pre-derived VM name.
.PARAMETER RunID
  Run identity that the VM notes must carry.
.PARAMETER ReadyTimeoutSeconds
  Maximum wait for Running state and for the guest heartbeat.

.OUTPUTS
  vm_name, run_id, vm_state, heartbeat as key=value lines.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$VMName,
  [Parameter(Mandatory = $true)][string]$RunID,
  [Parameter(Mandatory = $true)][int]$ReadyTimeoutSeconds
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

Assert-VMName -VMName $VMName
Assert-VMRunID -RunID $RunID
if ($ReadyTimeoutSeconds -lt 1 -or $ReadyTimeoutSeconds -gt 3600) {
  throw ('refused: readiness timeout out of range: ' + $ReadyTimeoutSeconds)
}

$vm = Get-OwnedVM -VMName $VMName -RunID $RunID
if ($null -eq $vm) { throw ('refused: VM ' + $VMName + ' does not exist') }

if ($vm.State -eq 'Running') {
  Write-Output ('vm_name=' + $VMName)
  Write-Output ('run_id=' + $RunID)
  Write-Output 'vm_state=running'
  Write-Output 'heartbeat=already_running'
  exit 0
}

Start-VM -Name $VMName -ErrorAction Stop
$deadline = (Get-Date).AddSeconds($ReadyTimeoutSeconds)
do {
  Start-Sleep -Milliseconds 500
  $vm = Get-VMOrNull -VMName $VMName
} while ($null -ne $vm -and $vm.State -ne 'Running' -and (Get-Date) -lt $deadline)
if ($null -eq $vm -or $vm.State -ne 'Running') {
  throw ('refused: VM ' + $VMName + ' did not reach Running state')
}

try {
  Wait-VM -Name $VMName -For Heartbeat -Timeout $ReadyTimeoutSeconds -ErrorAction Stop | Out-Null
} catch {
  $reason = $_.Exception.Message.Trim()
  Write-Output ('vm_name=' + $VMName)
  Write-Output ('run_id=' + $RunID)
  Write-Output 'vm_state=running'
  Write-Output 'heartbeat=timeout'
  [Console]::Error.WriteLine('guest readiness failed: ' + $reason)
  exit 3
}

Write-Output ('vm_name=' + $VMName)
Write-Output ('run_id=' + $RunID)
Write-Output 'vm_state=running'
Write-Output 'heartbeat=ok'
exit 0
