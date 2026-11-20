#Requires -Version 5.1
<#
.SYNOPSIS
  Read-only prerequisite check for the Linux VM executor backend (U4).

.DESCRIPTION
  Verifies Hyper-V cmdlets, management permission, memory and disk headroom,
  the base VHDX and its sha256 fingerprint, and that the policy network is not
  a reserved network. It never creates, starts or modifies anything: no VM, no
  switch, no ACL, no elevation. Any unmet item is reported with a reason and the
  script exits non-zero (blocked).

.PARAMETER PolicyPath
  VM policy file to read. Defaults to deploy/executor/vm/policy.yml.

.OUTPUTS
  One "PASS|FAIL <check> (<reason>)" line per check. Exit 0 only if every check
  passes; exit 1 when any check is blocked; exit 2 on usage/setup errors.

.NOTES
  Output is ASCII on purpose so Windows PowerShell 5.1 renders it correctly
  without a UTF-8 BOM.
#>
[CmdletBinding()]
param(
  [string]$PolicyPath = ''
)

$ErrorActionPreference = 'Stop'
if (-not $PolicyPath) {
  # $PSScriptRoot is not populated in parameter defaults on Windows PowerShell 5.1.
  $scriptRoot = $PSScriptRoot
  if (-not $scriptRoot) { $scriptRoot = Split-Path -Parent $MyInvocation.MyCommand.Path }
  $PolicyPath = Join-Path $scriptRoot '..\deploy\executor\vm\policy.yml'
}
$results = New-Object System.Collections.ArrayList
$GIB = [long]1073741824
$HYPERV_ADMINS_SID = 'S-1-5-32-578'
$RESERVED_NETWORKS = @('host', 'default switch', 'defaultswitch', 'bridge', 'none', 'nat')
$RESERVED_PREFIXES = @('ctftutor-net', 'ctftutor_default', 'artex_', 'gzctf-', 'p3y-box-', 'agentrange_')

function Add-Result {
  param([string]$Name, [bool]$Ok, [string]$Reason = '')
  [void]$results.Add([pscustomobject]@{ Name = $Name; Ok = $Ok; Reason = $Reason })
}

function Read-PolicyValue {
  param([string]$Text, [string]$Key)
  $pattern = '(?m)^\s*(?:-\s*)?' + [regex]::Escape($Key) + ':\s*"?([^"\r\n]+?)"?\s*$'
  $match = [regex]::Match($Text, $pattern)
  if ($match.Success) { return $match.Groups[1].Value.Trim() }
  return ''
}

function Get-DriveLetter {
  param([string]$Path)
  if ($Path -match '^([A-Za-z]):') { return ($Matches[1].ToUpper() + ':') }
  return ''
}

function Get-FreeBytes {
  param([string]$Drive)
  try {
    $disk = Get-CimInstance -ClassName Win32_LogicalDisk -Filter ("DeviceID='" + $Drive + "'") -ErrorAction Stop
    if ($null -eq $disk) { return $null }
    return [long]$disk.FreeSpace
  } catch {
    return $null
  }
}

if (-not (Test-Path -LiteralPath $PolicyPath -PathType Leaf)) {
  Write-Host ('FAIL policy: file missing (' + $PolicyPath + ')')
  exit 2
}

try {
  # Policy files are UTF-8 without BOM; Windows PowerShell 5.1 would decode them
  # as ANSI and merge lines, so read the bytes explicitly.
  $resolvedPolicy = (Resolve-Path -LiteralPath $PolicyPath -ErrorAction Stop).Path
  $policyText = [System.IO.File]::ReadAllText($resolvedPolicy, [System.Text.Encoding]::UTF8)
} catch {
  Write-Host ('FAIL policy: unreadable (' + $_.Exception.Message + ')')
  exit 2
}

# --- policy values ---------------------------------------------------------
$vcpus = 0
$memoryBytes = [long]0
$diskBytes = [long]0
$artifactBytes = [long]0
$parsed = $true
foreach ($pair in @(
    @('vcpus', 'vcpus'),
    @('memory_bytes', 'memoryBytes'),
    @('disk_bytes', 'diskBytes'),
    @('artifact_bytes', 'artifactBytes')
  )) {
  $raw = Read-PolicyValue -Text $policyText -Key $pair[0]
  $value = [long]0
  if (-not [long]::TryParse($raw, [ref]$value) -or $value -le 0) {
    Add-Result ('policy: ' + $pair[0] + ' is a positive integer') $false ($raw)
    $parsed = $false
  } else {
    Set-Variable -Name $pair[1] -Value $value
  }
}

$workspaceRoot = Read-PolicyValue -Text $policyText -Key 'workspace_root'
$vhdxPath = Read-PolicyValue -Text $policyText -Key 'path'
$vhdxDigest = Read-PolicyValue -Text $policyText -Key 'digest'
$networkName = Read-PolicyValue -Text $policyText -Key 'name'
$concurrency = Read-PolicyValue -Text $policyText -Key 'concurrency'

Add-Result 'policy: workspace_root is an absolute path' ([bool]($workspaceRoot -match '^(/|[A-Za-z]:[\\/])')) ($workspaceRoot)
Add-Result 'policy: base VHDX path is an absolute path' ([bool]($vhdxPath -match '^(/|[A-Za-z]:[\\/])')) ($vhdxPath)
Add-Result 'policy: base VHDX digest is sha256' ([bool]($vhdxDigest -match '^sha256:[0-9a-f]{64}$')) ($vhdxDigest)
Add-Result 'policy: concurrency is 1' ($concurrency -eq '1') ($concurrency)
if (-not $parsed) { $memoryBytes = [long]0; $diskBytes = [long]0; $artifactBytes = [long]0 }

# --- Hyper-V availability and permission -----------------------------------
$hypervModule = Get-Module -ListAvailable -Name 'Hyper-V' -ErrorAction SilentlyContinue
$hypervCmdlet = Get-Command -Name 'Get-VMSwitch' -ErrorAction SilentlyContinue
Add-Result 'hyperv: cmdlets available' ([bool]($null -ne $hypervCmdlet)) `
  ($(if ($null -ne $hypervModule) { 'module found' } else { 'Hyper-V module not installed' }))

$isElevated = $false
try {
  $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
  $principal = New-Object Security.Principal.WindowsPrincipal($identity)
  $isElevated = $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
} catch {
  $isElevated = $false
}
Add-Result 'permission: elevated session' $isElevated ($(if ($isElevated) { 'administrator' } else { 'not elevated' }))

$inHyperVAdmins = $false
try {
  $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
  $sids = @($identity.Groups | ForEach-Object { $_.Value })
  $inHyperVAdmins = $sids -contains $HYPERV_ADMINS_SID
} catch {
  $inHyperVAdmins = $false
}
Add-Result 'permission: Hyper-V Administrators membership' $inHyperVAdmins `
  ($(if ($inHyperVAdmins) { 'member' } else { 'not a member' }))

try {
  $switches = @(Get-VMSwitch -ErrorAction Stop)
  Add-Result 'hyperv: management API readable' $true ($switches.Count.ToString() + ' switch(es)')
  $switchNames = @($switches | ForEach-Object { $_.Name })
} catch {
  $switchNames = @()
  Add-Result 'hyperv: management API readable' $false ('blocked: management permission missing (' + $_.Exception.Message.Trim() + ')')
}

# --- network policy --------------------------------------------------------
$normalized = $networkName.ToLowerInvariant()
$reserved = ($RESERVED_NETWORKS -contains $normalized)
foreach ($prefix in $RESERVED_PREFIXES) {
  if ($normalized.StartsWith($prefix)) { $reserved = $true }
}
Add-Result 'network: policy name is not a reserved network' ([bool]($networkName -and -not $reserved)) ($networkName)

if ($networkName) {
  if (@($switchNames).Count -gt 0) {
    $exists = @($switchNames | Where-Object { $_ -eq $networkName }).Count -gt 0
    Add-Result 'network: internal switch exists' $exists ($(if ($exists) { $networkName } else { 'not created yet: ' + $networkName }))
  } else {
    Add-Result 'network: internal switch exists' $false ('blocked: switch list unavailable (' + $networkName + ')')
  }
}

# --- memory headroom -------------------------------------------------------
$requiredMemory = $memoryBytes + $GIB
try {
  $os = Get-CimInstance -ClassName Win32_OperatingSystem -ErrorAction Stop
  $freeMemory = [long]$os.FreePhysicalMemory * 1024
  $totalMemory = [long]$os.TotalVisibleMemorySize * 1024
  Add-Result 'resource: free memory for one VM' ($freeMemory -ge $requiredMemory) `
    ('free ' + [math]::Round($freeMemory / $GIB, 2) + ' GiB / total ' + [math]::Round($totalMemory / $GIB, 2) +
      ' GiB / required ' + [math]::Round($requiredMemory / $GIB, 2) + ' GiB')
} catch {
  Add-Result 'resource: free memory for one VM' $false ('unreadable: ' + $_.Exception.Message.Trim())
}

# --- disk headroom ---------------------------------------------------------
$requiredDisk = $diskBytes + $artifactBytes + $GIB
$checkedDrives = New-Object System.Collections.ArrayList
foreach ($target in @($workspaceRoot, $vhdxPath)) {
  if (-not $target) { continue }
  $drive = Get-DriveLetter -Path $target
  if (-not $drive) {
    Add-Result ('resource: disk headroom for ' + $target) $false 'no drive letter in policy path'
    continue
  }
  if ($checkedDrives -contains $drive) { continue }
  [void]$checkedDrives.Add($drive)
  $freeBytes = Get-FreeBytes -Drive $drive
  if ($null -eq $freeBytes) {
    Add-Result ('resource: disk headroom on ' + $drive) $false 'free space unreadable'
  } else {
    Add-Result ('resource: disk headroom on ' + $drive) ($freeBytes -ge $requiredDisk) `
      ('free ' + [math]::Round($freeBytes / $GIB, 2) + ' GiB / required ' + [math]::Round($requiredDisk / $GIB, 2) + ' GiB')
  }
}

# --- base VHDX and fingerprint --------------------------------------------
if (-not $vhdxPath) {
  Add-Result 'image: base VHDX exists' $false 'policy has no base VHDX path'
} elseif (-not (Test-Path -LiteralPath $vhdxPath -PathType Leaf)) {
  Add-Result 'image: base VHDX exists' $false ('blocked: not found (' + $vhdxPath + ')')
} else {
  Add-Result 'image: base VHDX exists' $true $vhdxPath
  if ($vhdxDigest -match '^sha256:0{64}$') {
    Add-Result 'image: base VHDX fingerprint registered' $false 'blocked: digest is still the placeholder value'
  } else {
    try {
      $actual = (Get-FileHash -LiteralPath $vhdxPath -Algorithm SHA256 -ErrorAction Stop).Hash.ToLowerInvariant()
      $expected = $vhdxDigest.Substring('sha256:'.Length)
      Add-Result 'image: base VHDX fingerprint matches policy' ($actual -eq $expected) `
        ('actual sha256:' + $actual.Substring(0, 16) + '...')
    } catch {
      Add-Result 'image: base VHDX fingerprint matches policy' $false ('unreadable: ' + $_.Exception.Message.Trim())
    }
  }
}

# --- summary ---------------------------------------------------------------
$failed = @($results | Where-Object { -not $_.Ok })
foreach ($result in $results) {
  $status = $(if ($result.Ok) { 'PASS' } else { 'FAIL' })
  $suffix = $(if ($result.Reason) { ' (' + $result.Reason + ')' } else { '' })
  Write-Host ($status + ' ' + $result.Name + $suffix)
}

if ($failed.Count -gt 0) {
  Write-Host ('')
  Write-Host ('BLOCKED ' + $failed.Count + ' of ' + $results.Count + ' checks; VM start is not authorised on this host.')
  exit 1
}

Write-Host ('')
Write-Host ('PASS ' + $results.Count + ' checks; prerequisites satisfied (this script still creates nothing).')
exit 0
