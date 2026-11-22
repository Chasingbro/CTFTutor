#Requires -Version 5.1
<#
.SYNOPSIS
  Creates one temporary generation 2 Linux VM for a single run.

.DESCRIPTION
  Creates a differencing disk under the run workspace and a generation 2 VM
  attached to it. The base VHDX is only ever used as New-VHD -ParentPath: this
  script never writes to it. The VM carries the ownership notes
  (ctftutor.executor=1, run_id, backend=linux_vm) that every later
  stop/remove/collect call verifies before acting.

  Refused when: the VM name is not derived from ctftutor-vm-<safe>-<hash>, the
  differencing disk or config path escapes the run workspace, the base VHDX
  digest differs from the policy value, the switch is reserved/non-internal, or
  the name is already held by a VM that is not this run.

.PARAMETER VMName
  Pre-derived VM name (ctftutor-vm-<safe>-<hash>).
.PARAMETER RunID
  Run identity written into the VM notes.
.PARAMETER Workspace
  Absolute run workspace directory.
.PARAMETER WorkspaceRoot
  Absolute registered workspace root that must contain Workspace.
.PARAMETER BaseVhdPath
  Absolute read-only base VHDX path.
.PARAMETER DiffVhdPath
  Absolute path of the per-run differencing disk (<workspace>/disk/diff.vhdx).
.PARAMETER SwitchName
  Exact internal switch name registered in the policy.
.PARAMETER VCPUs
  Virtual processor count from the policy-bounded run budget.
.PARAMETER MemoryBytes
  Startup memory from the policy-bounded run budget.
.PARAMETER SecureBoot
  Required On/Off from the registered disk policy. On uses the Linux CA template;
  Off is an explicit per-disk authorization, never a compatibility fallback.
.PARAMETER ExpectedBaseDigest
  sha256:<64 hex> recorded in the policy; the base disk must match it.

.OUTPUTS
  vm_name, run_id, vm_state, diff_disk, diff_disk_state, base_digest as
  key=value lines. Exit 0 on success, non-zero when refused.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$VMName,
  [Parameter(Mandatory = $true)][string]$RunID,
  [Parameter(Mandatory = $true)][string]$Workspace,
  [Parameter(Mandatory = $true)][string]$WorkspaceRoot,
  [Parameter(Mandatory = $true)][string]$BaseVhdPath,
  [Parameter(Mandatory = $true)][string]$DiffVhdPath,
  [Parameter(Mandatory = $true)][string]$SwitchName,
  [Parameter(Mandatory = $true)][int]$VCPUs,
  [Parameter(Mandatory = $true)][long]$MemoryBytes,
  [Parameter(Mandatory = $true)][ValidateSet('On', 'Off')][string]$SecureBoot,
  [Parameter(Mandatory = $true)][string]$ExpectedBaseDigest
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

Assert-VMName -VMName $VMName
Assert-VMRunID -RunID $RunID
Assert-InternalSwitchName -SwitchName $SwitchName
$fullWorkspace = Assert-UnderRoot -Root $WorkspaceRoot -Path $Workspace -What 'run workspace'
$fullDiff = Assert-DiffDiskPath -Workspace $fullWorkspace -WorkspaceRoot $WorkspaceRoot -DiffVhdPath $DiffVhdPath

if ($VCPUs -lt 1 -or $VCPUs -gt 8) { throw ('refused: vCPU count out of range: ' + $VCPUs) }
$minMemory = 256MB
$maxMemory = 64GB
if ($MemoryBytes -lt $minMemory -or $MemoryBytes -gt $maxMemory) {
  throw ('refused: memory out of range: ' + $MemoryBytes)
}

# --- base disk: read-only parent, digest must match the policy -------------
$fullBase = Resolve-AbsolutePath -Path $BaseVhdPath
if (-not [System.IO.Path]::GetExtension($fullBase).Equals('.vhdx', [System.StringComparison]::OrdinalIgnoreCase)) {
  throw ('refused: base disk must be a .vhdx file: ' + $BaseVhdPath)
}
if (-not (Test-Path -LiteralPath $fullBase -PathType Leaf)) {
  throw ('refused: base VHDX is missing: ' + $BaseVhdPath)
}
$baseRoot = (Resolve-AbsolutePath -Path $WorkspaceRoot).TrimEnd('\', '/')
if ($fullBase.StartsWith($baseRoot + [System.IO.Path]::DirectorySeparatorChar, [System.StringComparison]::OrdinalIgnoreCase)) {
  throw 'refused: base disk must not live inside the workspace root'
}
$expected = $ExpectedBaseDigest.ToLowerInvariant()
if (-not $expected.StartsWith('sha256:')) {
  throw 'refused: expected base digest must use the sha256: prefix'
}
$actualDigest = (Get-FileHash -LiteralPath $fullBase -Algorithm SHA256 -ErrorAction Stop).Hash.ToLowerInvariant()
if ($actualDigest -ne $expected.Substring('sha256:'.Length)) {
  throw ('refused: base VHDX digest does not match the policy (' + $actualDigest.Substring(0, 16) + '...)')
}

# --- switch: registered name only, internal type only ----------------------
try {
  $switch = Get-VMSwitch -Name $SwitchName -ErrorAction Stop
} catch {
  throw ('refused: cannot read switch ' + $SwitchName + ': ' + $_.Exception.Message.Trim())
}
if ($switch.SwitchType -ne 'Internal') {
  throw ('refused: switch ' + $SwitchName + ' is ' + $switch.SwitchType + ', internal is required')
}

# --- idempotent reuse of this run's own VM ---------------------------------
$existing = Get-VMOrNull -VMName $VMName
if ($null -ne $existing) {
  $owned = Get-OwnedVM -VMName $VMName -RunID $RunID
  if ($null -eq $owned) { throw ('refused: VM ' + $VMName + ' disappeared while creating') }
  $firmware = Get-VMFirmware -VMName $VMName -ErrorAction Stop
  if ($firmware.SecureBoot -ne $SecureBoot -or ($SecureBoot -eq 'On' -and $firmware.SecureBootTemplate -ne 'MicrosoftUEFICertificateAuthority')) {
    throw ('refused: existing VM ' + $VMName + ' SecureBoot does not match the registered disk firmware policy')
  }
  Write-Output ('vm_name=' + $VMName)
  Write-Output ('run_id=' + $RunID)
  Write-Output ('vm_state=' + $owned.State.ToString().ToLowerInvariant())
  Write-Output ('diff_disk=' + $DiffDiskRelative)
  Write-Output 'diff_disk_state=existing'
  Write-Output ('base_digest=' + $expected)
  exit 0
}

# --- differencing disk -----------------------------------------------------
$diskDir = [System.IO.Path]::GetDirectoryName($fullDiff)
if (-not (Test-Path -LiteralPath $diskDir -PathType Container)) {
  [void](New-Item -ItemType Directory -Path $diskDir -Force)
}
if (Test-Path -LiteralPath $fullDiff) {
  Remove-Item -LiteralPath $fullDiff -Force -ErrorAction Stop
}
New-VHD -ParentPath $fullBase -Path $fullDiff -Differencing -ErrorAction Stop | Out-Null

$configDir = Join-Path $fullWorkspace 'vm'
if (-not (Test-Path -LiteralPath $configDir -PathType Container)) {
  [void](New-Item -ItemType Directory -Path $configDir -Force)
}

$created = $false
try {
  New-VM -Name $VMName -Generation 2 -MemoryStartupBytes $MemoryBytes `
    -VHDPath $fullDiff -SwitchName $SwitchName -Path $configDir -ErrorAction Stop | Out-Null
  $created = $true
  # Notes are the ownership proof for every later stop/remove/collect call.
  Set-VM -Name $VMName -Notes (New-OwnedVMNotes -RunID $RunID) -ErrorAction Stop
  if ($SecureBoot -eq 'On') {
    Set-VMFirmware -VMName $VMName -EnableSecureBoot On `
      -SecureBootTemplate MicrosoftUEFICertificateAuthority -ErrorAction Stop
  } else {
    Set-VMFirmware -VMName $VMName -EnableSecureBoot Off -ErrorAction Stop
  }
  Set-VMProcessor -VMName $VMName -Count $VCPUs -ErrorAction Stop
  Set-VMMemory -VMName $VMName -DynamicMemoryEnabled $false -ErrorAction Stop
  Set-VM -Name $VMName -AutomaticCheckpointsEnabled $false -ErrorAction Stop
  $verified = Get-OwnedVM -VMName $VMName -RunID $RunID
  if ($null -eq $verified) { throw 'refused: VM notes were not written' }
} catch {
  $creationError = $_
  $confirmedAbsent = $false
  try {
    if ($created) { Remove-VM -Name $VMName -Force -ErrorAction Stop }
    $confirmedAbsent = ($null -eq (Get-VMOrNull -VMName $VMName))
  } catch {
    # Preserve the disk and ownership state for Go's independent Destroy.
    $confirmedAbsent = $false
  }
  if ($confirmedAbsent -and (Test-Path -LiteralPath $fullDiff)) {
    Remove-Item -LiteralPath $fullDiff -Force -ErrorAction Stop
  }
  throw $creationError
}

$vm = Get-VMOrNull -VMName $VMName
if ($null -eq $vm) { throw 'refused: VM disappeared after creation' }
Write-Output ('vm_name=' + $VMName)
Write-Output ('run_id=' + $RunID)
Write-Output ('vm_state=' + $vm.State.ToString().ToLowerInvariant())
Write-Output ('diff_disk=' + $DiffDiskRelative)
Write-Output 'diff_disk_state=created'
Write-Output ('base_digest=' + $expected)
exit 0
