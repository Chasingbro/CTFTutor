#Requires -Version 5.1
# Get-VM is always a local fake; this suite never invokes Hyper-V.
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

function Assert-Test($Condition, [string]$Message) {
  if (-not $Condition) { throw $Message }
}

function Invoke-LookupCase([string]$Case) {
  $name = 'ctftutor-vm-u10-0123456789ab'
  $exactID = 'InvalidParameter,Microsoft.HyperV.PowerShell.Commands.GetVM'
  $category = [System.Management.Automation.ErrorCategory]::InvalidArgument
  $errorID = $exactID
  $enumerationFailure = $false
  $expectedEnumeration = 1
  $expectedThrow = $false
  $expectTarget = $false
  $direct = $false
  $targetVM = [pscustomobject]@{ Name = $name; Notes = (New-OwnedVMNotes -RunID 'u10-test'); State = 'Off' }
  $candidates = @()
  switch ($Case) {
    'object-not-found' { $category = [System.Management.Automation.ErrorCategory]::ObjectNotFound; $expectedEnumeration = 0 }
    'direct-target' { $direct = $true; $expectedEnumeration = 0; $expectTarget = $true }
    'exact-empty' { }
    'exact-unrelated' { $candidates = @([pscustomobject]@{ Name = 'unrelated-vm' }) }
    'exact-target' { $candidates = @($targetVM); $expectTarget = $true }
    'exact-target-among-others' { $candidates = @([pscustomobject]@{ Name = 'unrelated-vm' }, $targetVM); $expectTarget = $true }
    'ordinal-case' { $candidates = @([pscustomobject]@{ Name = $name.ToUpperInvariant() }) }
    'wildcard-star' { $name = 'u10*'; $candidates = @([pscustomobject]@{ Name = 'u10-other' }) }
    'wildcard-question' { $name = 'u10?'; $candidates = @([pscustomobject]@{ Name = 'u10x' }) }
    'wildcard-bracket' { $name = 'u10[ab]'; $candidates = @([pscustomobject]@{ Name = 'u10a' }) }
    'wildcard-literal-target' { $name = 'u10*'; $targetVM.Name = $name; $candidates = @($targetVM); $expectTarget = $true }
    'other-invalid-argument' { $errorID = 'OtherInvalidParameter'; $expectedThrow = $true; $expectedEnumeration = 0 }
    'near-error-id' { $errorID = $exactID + ',extra'; $expectedThrow = $true; $expectedEnumeration = 0 }
    'access-denied' { $category = [System.Management.Automation.ErrorCategory]::PermissionDenied; $expectedThrow = $true; $expectedEnumeration = 0 }
    'other-exception' { $category = [System.Management.Automation.ErrorCategory]::NotSpecified; $expectedThrow = $true; $expectedEnumeration = 0 }
    'enumeration-permission-denied' { $enumerationFailure = $true; $expectedThrow = $true }
    'enumeration-management-error' { $enumerationFailure = $true; $expectedThrow = $true }
    'foreign-target' { $targetVM.Notes = ''; $candidates = @($targetVM); $expectedThrow = $true }
    default { throw ('unknown test case: ' + $Case) }
  }
  $calls = New-Object 'System.Collections.Generic.List[string]'
  function Get-VM {
    [CmdletBinding()]param([string]$Name)
    Assert-Test ($PSBoundParameters['ErrorAction'] -eq 'Stop') 'queries must use ErrorAction Stop'
    if ($PSBoundParameters.ContainsKey('Name')) {
      $calls.Add('named')
      Assert-Test ([string]::Equals($Name, $name, [System.StringComparison]::Ordinal)) 'named query changed the input'
      if ($direct) { return $targetVM }
      $record = New-Object System.Management.Automation.ErrorRecord (
        (New-Object System.InvalidOperationException 'fake named lookup failure'), $errorID, $category, $Name)
      # ThrowTerminatingError appends the fake function name to FullyQualifiedErrorId.
      throw $record
    }
    $calls.Add('enumerate')
    if ($enumerationFailure) {
      if ($Case -eq 'enumeration-permission-denied') {
        Write-Error 'fake enumeration permission denied' -Category PermissionDenied -ErrorAction Stop
      }
      # Even partial output must not be interpreted as a successful enumeration.
      Write-Output $targetVM
      throw 'fake enumeration management failure'
    }
    return $candidates
  }
  $caught = $null
  $result = $null
  try {
    if ($Case -eq 'foreign-target') {
      $result = Get-OwnedVM -VMName $name -RunID 'u10-test'
    } else {
      $result = Get-VMOrNull -VMName $name
    }
  } catch { $caught = $_ }
  Assert-Test (($null -ne $caught) -eq $expectedThrow) ('unexpected throw/absence: ' + $caught)
  Assert-Test (@($calls | Where-Object { $_ -eq 'named' }).Count -eq 1) 'expected exactly one named query'
  Assert-Test (@($calls | Where-Object { $_ -eq 'enumerate' }).Count -eq $expectedEnumeration) 'unexpected fallback count'
  if (-not $expectedThrow) {
    if ($expectTarget) {
      Assert-Test ([object]::ReferenceEquals($result, $targetVM)) 'existing target must be returned, never absent'
    } else {
      Assert-Test ($null -eq $result) 'successful enumeration without ordinal exact target must be absent'
    }
  }
}

$passed = 0
$failed = 0
foreach ($case in @('object-not-found', 'direct-target', 'exact-empty', 'exact-unrelated',
    'exact-target', 'exact-target-among-others', 'ordinal-case', 'wildcard-star',
    'wildcard-question', 'wildcard-bracket', 'wildcard-literal-target',
    'other-invalid-argument', 'near-error-id', 'access-denied', 'other-exception',
    'enumeration-permission-denied', 'enumeration-management-error', 'foreign-target')) {
  try {
    Invoke-LookupCase -Case $case
    $passed++
    Write-Output ('PASS ' + $case)
  } catch {
    $failed++
    Write-Output ('FAIL ' + $case + ': ' + $_.Exception.Message)
  }
}
Write-Output ('RESULT PASS=' + $passed + ' FAIL=' + $failed + ' SKIP=0')
if ($failed) { exit 1 }
