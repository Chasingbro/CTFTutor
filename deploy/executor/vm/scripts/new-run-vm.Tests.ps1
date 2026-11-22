#Requires -Version 5.1
# All Hyper-V and filesystem commands are local fakes; no real disks or VMs are used.
$ErrorActionPreference = 'Stop'
$target = Join-Path $PSScriptRoot 'new-run-vm.ps1'
$tokens = $null
$parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile($target, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count) { throw ($parseErrors | Out-String) }
. (Join-Path $PSScriptRoot '_vm-common.ps1')

function Assert-Test($Condition, [string]$Message) {
  if (-not $Condition) { throw $Message }
}

function Invoke-FirmwareCase([string]$Case) {
  $global:u10Testevents = New-Object 'System.Collections.Generic.List[string]'
  $global:u10TestfakeVM = $null
  $global:u10TestdiskExists = $false
  $global:u10TestfirmwareFailure = ($Case -in @('firmware-failure', 'remove-failure', 'remove-noop', 'cleanup-query-failure'))
  $global:u10Testcase = $Case
  $global:u10Teststarts = 0
  $global:u10TestremoveAttempted = $false
  $global:u10Testfirmware = [pscustomobject]@{
    SecureBoot = 'On'
    SecureBootTemplate = 'MicrosoftUEFICertificateAuthority'
  }
  $params = @{
    VMName = 'ctftutor-vm-u10-0123456789ab'
    RunID = 'u10-firmware-test'
    WorkspaceRoot = 'D:\u10-fake-workspaces'
    Workspace = 'D:\u10-fake-workspaces\run'
    BaseVhdPath = 'D:\u10-fake-base\linux.vhdx'
    DiffVhdPath = 'D:\u10-fake-workspaces\run\disk\diff.vhdx'
    SwitchName = 'u10-test-internal'
    VCPUs = 1
    MemoryBytes = 512MB
    SecureBoot = 'On'
    ExpectedBaseDigest = ('sha256:' + ('a' * 64))
  }
  if ($Case -like 'existing-*' -or $Case -eq 'foreign') {
    $global:u10TestfakeVM = [pscustomobject]@{ State = 'Off'; Notes = (New-OwnedVMNotes -RunID $params.RunID) }
    $global:u10TestdiskExists = $true
    if ($Case -eq 'existing-windows') { $global:u10Testfirmware.SecureBootTemplate = 'MicrosoftWindows' }
    if ($Case -eq 'existing-off') { $global:u10Testfirmware.SecureBoot = 'Off' }
    if ($Case -eq 'foreign') { $global:u10TestfakeVM.Notes = New-OwnedVMNotes -RunID 'another-run' }
  }
  if ($Case -in @('created-off', 'existing-off-good', 'existing-on-mismatch')) { $params.SecureBoot = 'Off' }
  if ($Case -eq 'existing-off-good') { $global:u10Testfirmware.SecureBoot = 'Off'; $global:u10Testfirmware.SecureBootTemplate = 'MicrosoftWindows' }
  if ($Case -eq 'missing-firmware') { $params.Remove('SecureBoot') }
  if ($Case -eq 'invalid-firmware') { $params.SecureBoot = 'Auto' }
  if ($Case -eq 'digest-mismatch') { $params.ExpectedBaseDigest = ('sha256:' + ('b' * 64)) }
  if ($Case -eq 'escaped-path') { $params.DiffVhdPath = 'D:\u10-outside\disk\diff.vhdx' }
  if ($Case -eq 'reserved-switch') { $params.SwitchName = 'Default Switch' }

  function Get-VM {
    [CmdletBinding()]param($Name)
    Assert-Test ($Name -eq $params.VMName) 'VM read must target this run VM'
    if ($global:u10Testcase -eq 'cleanup-query-failure' -and $global:u10TestremoveAttempted) { throw 'injected query failure' }
    if ($null -eq $global:u10TestfakeVM) {
      Write-Error 'fake VM absent' -Category ObjectNotFound -ErrorAction Stop
    }
    return $global:u10TestfakeVM
  }
  function Test-Path {
    param($LiteralPath, $PathType)
    if ($LiteralPath -eq $params.DiffVhdPath) { return $global:u10TestdiskExists }
    return $true
  }
  function Get-FileHash {
    [CmdletBinding()]param($LiteralPath, $Algorithm)
    return [pscustomobject]@{ Hash = ('a' * 64) }
  }
  function Get-VMSwitch {
    [CmdletBinding()]param($Name)
    return [pscustomobject]@{ SwitchType = 'Internal' }
  }
  function New-VHD {
    [CmdletBinding()]param($ParentPath, $Path, [switch]$Differencing)
    $global:u10Testevents.Add('New-VHD')
    $global:u10TestdiskExists = $true
  }
  function New-VM {
    [CmdletBinding()]param($Name, $Generation, $MemoryStartupBytes, $VHDPath, $SwitchName, $Path)
    Assert-Test ($Generation -eq 2) 'new VM must be Generation 2'
    $global:u10Testevents.Add('New-VM')
    $global:u10TestfakeVM = [pscustomobject]@{ State = 'Off'; Notes = '' }
  }
  function Set-VM {
    [CmdletBinding()]param($Name, $Notes, $AutomaticCheckpointsEnabled)
    Assert-Test ($Name -eq $params.VMName) 'VM write must target this run VM'
    $global:u10Testevents.Add('Set-VM')
    if ($PSBoundParameters.ContainsKey('Notes')) { $global:u10TestfakeVM.Notes = $Notes }
  }
  function Set-VMProcessor {
    [CmdletBinding()]param($VMName, $Count)
    Assert-Test ($VMName -eq $params.VMName) 'processor write must target this run VM'
    $global:u10Testevents.Add('Set-VMProcessor')
  }
  function Set-VMMemory {
    [CmdletBinding()]param($VMName, $DynamicMemoryEnabled)
    Assert-Test ($VMName -eq $params.VMName) 'memory write must target this run VM'
    $global:u10Testevents.Add('Set-VMMemory')
  }
  function Set-VMFirmware {
    [CmdletBinding()]param($VMName, $EnableSecureBoot, $SecureBootTemplate)
    Assert-Test ($VMName -eq $params.VMName) 'firmware must target this run VM'
    Assert-Test ($EnableSecureBoot -eq $params.SecureBoot) 'SecureBoot must match explicit disk policy'
    if ($EnableSecureBoot -eq 'On') {
      Assert-Test ($SecureBootTemplate -eq 'MicrosoftUEFICertificateAuthority') 'Linux CA template required'
    } else {
      Assert-Test (-not $PSBoundParameters.ContainsKey('SecureBootTemplate')) 'Off must not set a certificate template'
    }
    Assert-Test ($global:u10TestfakeVM.Notes -eq (New-OwnedVMNotes -RunID $params.RunID)) 'ownership notes must precede firmware'
    $global:u10Testevents.Add('Set-VMFirmware')
    if ($global:u10TestfirmwareFailure) { throw 'injected firmware failure' }
  }
  function Get-VMFirmware {
    [CmdletBinding()]param($VMName)
    Assert-Test ($VMName -eq $params.VMName) 'firmware read must target this run VM'
    $global:u10Testevents.Add('Get-VMFirmware')
    return $global:u10Testfirmware
  }
  function Remove-VM {
    [CmdletBinding()]param($Name, [switch]$Force)
    Assert-Test ($Name -eq $params.VMName) 'cleanup must target this run VM'
    $global:u10Testevents.Add('Remove-VM')
    $global:u10TestremoveAttempted = $true
    if ($global:u10Testcase -eq 'remove-failure') { throw 'injected remove failure' }
    if ($global:u10Testcase -in @('remove-noop', 'cleanup-query-failure')) { return }
    $global:u10TestfakeVM = $null
  }
  function Remove-Item {
    [CmdletBinding()]param($LiteralPath, [switch]$Force)
    Assert-Test ($LiteralPath -eq $params.DiffVhdPath) 'cleanup must only remove run diff disk'
    $global:u10Testevents.Add('Remove-Diff')
    $global:u10TestdiskExists = $false
  }
  function New-Item { throw 'unexpected filesystem creation' }
  function Start-VM { $global:u10Teststarts++; throw 'creation script must not start a VM' }

  $failure = $null
  $output = @()
  try { $output = @(& $target @params) } catch { $failure = $_.Exception.Message }
  Assert-Test ($global:u10Teststarts -eq 0) 'creation must never Start-VM'
  switch ($Case) {
    { $_ -in @('remove-failure', 'remove-noop', 'cleanup-query-failure') } {
      Assert-Test ($null -ne $failure) 'configuration failure must propagate'
      Assert-Test ($global:u10TestremoveAttempted) 'cleanup VM removal was not attempted'
      Assert-Test (-not $global:u10Testevents.Contains('Remove-Diff')) 'uncertain VM removal must preserve diff'
      Assert-Test ($global:u10TestdiskExists -and $null -ne $global:u10TestfakeVM) 'partial VM and disk must remain for independent Destroy'
      Assert-Test ($global:u10TestfakeVM.Notes -eq (New-OwnedVMNotes -RunID $params.RunID)) 'ownership must remain recoverable'
    }
    { $_ -in @('created', 'created-off') } {
      Assert-Test ($null -eq $failure) ('unexpected failure: ' + $failure)
      Assert-Test ($global:u10Testevents.Contains('Set-VMFirmware')) 'missing Set-VMFirmware before returning created VM'
      Assert-Test ($global:u10Testevents.IndexOf('Set-VMFirmware') -gt $global:u10Testevents.IndexOf('New-VM')) 'firmware must follow creation'
      Assert-Test ($output -contains 'diff_disk_state=created') 'missing created result'
    }
    'firmware-failure' {
      Assert-Test ($failure -eq 'injected firmware failure') ('firmware error must propagate, got: ' + $failure)
      Assert-Test (($global:u10Testevents -join ',') -match 'Set-VMFirmware,Remove-VM,Remove-Diff$') 'firmware failure must run VM and diff cleanup in order'
      Assert-Test ($null -eq $global:u10TestfakeVM -and -not $global:u10TestdiskExists) 'failed creation must leave no run VM/diff'
    }
    { $_ -in @('existing-good', 'existing-off-good') } {
      Assert-Test ($null -eq $failure) ('unexpected failure: ' + $failure)
      Assert-Test (($global:u10Testevents -join ',') -eq 'Get-VMFirmware') 'existing VM must only read firmware'
      Assert-Test ($output -contains 'diff_disk_state=existing') 'missing existing result'
    }
    { $_ -in @('existing-windows', 'existing-off', 'existing-on-mismatch') } {
      Assert-Test ($failure -like 'refused:*SecureBoot*') ('bad existing firmware must be refused explicitly, got: ' + $failure)
      Assert-Test (($global:u10Testevents -join ',') -eq 'Get-VMFirmware') 'bad existing VM must not be mutated or cleaned up'
      Assert-Test ($null -ne $global:u10TestfakeVM -and $global:u10TestdiskExists) 'existing VM/diff must remain untouched'
    }
    { $_ -in @('missing-firmware', 'invalid-firmware') } {
      Assert-Test ($null -ne $failure) 'parameter binding must refuse missing/invalid firmware'
      Assert-Test ($global:u10Testevents.Count -eq 0) 'bad parameter must not mutate VM'
    }
    default {
      Assert-Test ($failure -like 'refused:*') ('guard must refuse: ' + $Case)
      Assert-Test ($global:u10Testevents.Count -eq 0) 'guard must refuse before firmware or mutation'
    }
  }
}

$passed = 0
$failed = 0
foreach ($case in @('created', 'created-off', 'firmware-failure', 'remove-failure', 'remove-noop', 'cleanup-query-failure', 'existing-good', 'existing-off-good', 'existing-windows', 'existing-off', 'existing-on-mismatch', 'missing-firmware', 'invalid-firmware', 'digest-mismatch', 'foreign', 'escaped-path', 'reserved-switch')) {
  try {
    Invoke-FirmwareCase $case
    $passed++
    Write-Output ('PASS ' + $case)
  } catch {
    $failed++
    Write-Output ('FAIL ' + $case + ': ' + $_.Exception.Message)
  }
}
# Creation must remain separate from startup, regardless of which branch executes.
$starts = $ast.FindAll({ param($node) $node -is [System.Management.Automation.Language.CommandAst] -and $node.GetCommandName() -eq 'Start-VM' }, $true)
if ($starts.Count) { $failed++; Write-Output 'FAIL creation script contains Start-VM' }
Write-Output ('Tests: {0} passed, {1} failed' -f $passed, $failed)
if ($failed) { exit 1 }
