#Requires -Version 5.1
<#
.SYNOPSIS
  Shared guards for the U5 per-run Hyper-V VM scripts.

.DESCRIPTION
  Every script in this directory takes explicit parameters only: no wildcard
  targets, no command strings, no caller-supplied script paths. This file keeps
  the ownership rules identical everywhere: VM name shape, notes verification
  (ctftutor.executor / run_id / backend), path containment and the internal
  switch allow list.

.NOTES
  Dot-source this file, do not execute it. Output stays ASCII so Windows
  PowerShell 5.1 renders it without a BOM.
#>

$ExecutorNoteKey = 'ctftutor.executor'
$ExecutorNoteValue = '1'
$BackendNoteKey = 'backend'
$BackendNoteValue = 'linux_vm'
$RunIDNoteKey = 'run_id'
$VMNamePattern = '^ctftutor-vm-[a-z0-9][a-z0-9._-]{0,39}-[0-9a-f]{12}$'
$DiffDiskFileName = 'diff.vhdx'
$DiffDiskDirName = 'disk'
$DiffDiskRelative = 'disk/diff.vhdx'
$ReservedSwitchNames = @('default switch', 'defaultswitch', 'default', 'host', 'nat', 'bridge', 'none')
$ReservedSwitchPrefixes = @('ctftutor-net', 'ctftutor_default', 'artex_', 'gzctf-', 'p3y-box-', 'agentrange-')

function Assert-VMRunID {
  param([Parameter(Mandatory = $true)][string]$RunID)
  if ([string]::IsNullOrWhiteSpace($RunID)) { throw 'refused: run id is empty' }
  if ($RunID.Length -gt 128) { throw 'refused: run id is longer than 128 characters' }
  if ($RunID -match '[\x00-\x1f\x7f]') { throw 'refused: run id contains control characters' }
}

function Assert-VMName {
  param([Parameter(Mandatory = $true)][string]$VMName)
  if ($VMName -cnotmatch $VMNamePattern) {
    throw ('refused: VM name must be ctftutor-vm-<safe>-<hash>, got ' + $VMName)
  }
}

function Resolve-AbsolutePath {
  param([Parameter(Mandatory = $true)][string]$Path)
  if (-not [System.IO.Path]::IsPathRooted($Path)) {
    throw ('refused: path is not absolute: ' + $Path)
  }
  return [System.IO.Path]::GetFullPath($Path)
}

function Assert-UnderRoot {
  param(
    [Parameter(Mandatory = $true)][string]$Root,
    [Parameter(Mandatory = $true)][string]$Path,
    [Parameter(Mandatory = $true)][string]$What
  )
  $fullRoot = (Resolve-AbsolutePath -Path $Root).TrimEnd('\', '/')
  $full = Resolve-AbsolutePath -Path $Path
  $separator = [System.IO.Path]::DirectorySeparatorChar
  if (-not $full.StartsWith($fullRoot + $separator, [System.StringComparison]::OrdinalIgnoreCase)) {
    throw ('refused: ' + $What + ' escapes the registered root: ' + $Path)
  }
  return $full
}

function Assert-DiffDiskPath {
  param(
    [Parameter(Mandatory = $true)][string]$Workspace,
    [Parameter(Mandatory = $true)][string]$WorkspaceRoot,
    [Parameter(Mandatory = $true)][string]$DiffVhdPath
  )
  [void](Assert-UnderRoot -Root $WorkspaceRoot -Path $Workspace -What 'run workspace')
  $full = Assert-UnderRoot -Root $Workspace -Path $DiffVhdPath -What 'differencing disk'
  if ([System.IO.Path]::GetFileName($full) -ne $DiffDiskFileName) {
    throw ('refused: differencing disk must be named ' + $DiffDiskFileName + ': ' + $DiffVhdPath)
  }
  $parent = [System.IO.Path]::GetDirectoryName($full)
  if ([System.IO.Path]::GetFileName($parent) -ne $DiffDiskDirName) {
    throw ('refused: differencing disk must live in the run ' + $DiffDiskDirName + ' directory: ' + $DiffVhdPath)
  }
  return $full
}

function Assert-InternalSwitchName {
  param([Parameter(Mandatory = $true)][string]$SwitchName)
  if ($SwitchName -match '[\\/\*\?]') {
    throw ('refused: switch name contains wildcard or path characters: ' + $SwitchName)
  }
  $lower = $SwitchName.ToLowerInvariant()
  if ($ReservedSwitchNames -contains $lower) {
    throw ('refused: switch is reserved for the host: ' + $SwitchName)
  }
  foreach ($prefix in $ReservedSwitchPrefixes) {
    if ($lower.StartsWith($prefix)) {
      throw ('refused: switch belongs to an existing service: ' + $SwitchName)
    }
  }
}

function Get-VMOrNull {
  param([Parameter(Mandatory = $true)][string]$VMName)
  try {
    return (Get-VM -Name $VMName -ErrorAction Stop)
  } catch {
    if ($_.CategoryInfo.Category -eq [System.Management.Automation.ErrorCategory]::ObjectNotFound) {
      return $null
    }
    # Hyper-V 2.0 also reports an absent named VM as this InvalidArgument.
    # Only a complete, successful enumeration can establish absence in that case.
    if ($_.CategoryInfo.Category -eq [System.Management.Automation.ErrorCategory]::InvalidArgument -and
        [string]::Equals($_.FullyQualifiedErrorId, 'InvalidParameter,Microsoft.HyperV.PowerShell.Commands.GetVM', [System.StringComparison]::Ordinal)) {
      $candidates = @(Get-VM -ErrorAction Stop)
      foreach ($candidate in $candidates) {
        if ([string]::Equals($candidate.Name, $VMName, [System.StringComparison]::Ordinal)) {
          return $candidate
        }
      }
      return $null
    }
    throw ('refused: cannot query VM ' + $VMName + ': ' + $_.Exception.Message.Trim())
  }
}

function Convert-NotesToMap {
  param([string]$Notes)
  $map = @{}
  if (-not $Notes) { return $map }
  foreach ($line in ($Notes -split "`r?`n")) {
    $trimmed = $line.Trim()
    if (-not $trimmed) { continue }
    $index = $trimmed.IndexOf('=')
    if ($index -le 0) { continue }
    $map[$trimmed.Substring(0, $index).Trim()] = $trimmed.Substring($index + 1).Trim()
  }
  return $map
}

function New-OwnedVMNotes {
  param([Parameter(Mandatory = $true)][string]$RunID)
  $lines = @(
    ($ExecutorNoteKey + '=' + $ExecutorNoteValue),
    ($RunIDNoteKey + '=' + $RunID),
    ($BackendNoteKey + '=' + $BackendNoteValue)
  )
  return ($lines -join "`r`n")
}

# Get-OwnedVM returns the VM when its notes prove this project and this run.
# It returns $null when the VM does not exist, and throws when the name is held
# by anything else: a name alone is never enough to touch a VM.
function Get-OwnedVM {
  param(
    [Parameter(Mandatory = $true)][string]$VMName,
    [Parameter(Mandatory = $true)][string]$RunID
  )
  Assert-VMName -VMName $VMName
  $vm = Get-VMOrNull -VMName $VMName
  if ($null -eq $vm) { return $null }
  $notes = Convert-NotesToMap -Notes $vm.Notes
  if ($notes[$ExecutorNoteKey] -ne $ExecutorNoteValue) {
    throw ('refused: VM ' + $VMName + ' was not created by the ctftutor executor')
  }
  if ($notes[$RunIDNoteKey] -ne $RunID) {
    throw ('refused: VM ' + $VMName + ' belongs to another run (' + $notes[$RunIDNoteKey] + ')')
  }
  if ($notes[$BackendNoteKey] -ne $BackendNoteValue) {
    throw ('refused: VM ' + $VMName + ' uses another backend (' + $notes[$BackendNoteKey] + ')')
  }
  return $vm
}

# Stop-OwnedVM asks the guest to shut down, waits GraceSeconds, then turns the
# VM off. Callers must have verified notes first.
function Stop-OwnedVM {
  param(
    [Parameter(Mandatory = $true)][string]$VMName,
    [Parameter(Mandatory = $true)][int]$GraceSeconds
  )
  $vm = Get-VMOrNull -VMName $VMName
  if ($null -eq $vm) { return 'absent' }
  if ($vm.State -eq 'Off') { return 'off' }
  try { Stop-VM -Name $VMName -ErrorAction Stop } catch { }
  $deadline = (Get-Date).AddSeconds($GraceSeconds)
  do {
    Start-Sleep -Milliseconds 500
    $vm = Get-VMOrNull -VMName $VMName
    if ($null -eq $vm) { return 'absent' }
  } while ($vm.State -ne 'Off' -and (Get-Date) -lt $deadline)
  if ($vm.State -ne 'Off') {
    Stop-VM -Name $VMName -TurnOff -Force -ErrorAction Stop
    $vm = Get-VMOrNull -VMName $VMName
  }
  if ($null -eq $vm) { return 'absent' }
  if ($vm.State -ne 'Off') {
    throw ('refused: VM ' + $VMName + ' did not stop, state ' + $vm.State)
  }
  return 'off'
}
