#Requires -Version 5.1
# Execute the real script with local fakes; no Hyper-V module or system mutation.
$ErrorActionPreference = 'Stop'
$target = Join-Path $PSScriptRoot 'set-run-vm-network.ps1'
. (Join-Path $PSScriptRoot '_vm-common.ps1')
function Assert-Test($Condition, [string]$Message) {
  if (-not $Condition) { throw $Message }
}
function Invoke-NetworkCase([string]$Case) {
  $events = New-Object 'System.Collections.Generic.List[string]'
  $rules = New-Object 'System.Collections.Generic.List[object]'
  $readbacks = New-Object 'System.Collections.Generic.List[string]'
  function Invoke-Fault([string]$Stage, [string]$Phase) {
    if ($Case -ceq ('fault-' + $Stage + '-' + $Phase)) { throw ('injected ' + $Stage + ' ' + $Phase + ' failure') }
  }
  $p = @{
    VMName = 'ctftutor-vm-u10-0123456789ab'; RunID = 'u10-network-test'
    SwitchName = 'u10-dedicated-internal'; HostIPv4 = '192.168.253.1'
    GuestIPv4 = '192.168.253.2'; PrefixLength = 29; GuestMAC = '00155D010203'
  }
  $vm = [pscustomobject]@{ State = 'Off'; Notes = (New-OwnedVMNotes -RunID $p.RunID) }
  $nic = [pscustomobject]@{
    Id = 'nic-1'; SwitchName = $p.SwitchName; SwitchId = 'switch-1'
    MacAddress = '00155D998877'; DynamicMacAddressEnabled = $true
    MacAddressSpoofing = 'On'; DhcpGuard = 'Off'; RouterGuard = 'Off'
  }
  switch ($Case) {
    'foreign' { $vm.Notes = New-OwnedVMNotes -RunID 'other' }
    'unowned' { $vm.Notes = '' }
    'running' { $vm.State = 'Running' }
    'reserved-switch' { $p.SwitchName = 'Default Switch' }
    'business-switch' { $p.SwitchName = 'artex_business' }
    'switch-control' { $p.SwitchName += "`n" }
    'switch-wildcard' { $p.SwitchName += '[ab]' }
    'public-ip' { $p.HostIPv4 = '8.8.8.8' }
    'ip-control' { $p.HostIPv4 += "`n" }
    'ip-wildcard' { $p.HostIPv4 = '192.168.253.*' }
    'ip-short' { $p.HostIPv4 = '127.1' }
    'ip-leading-zero' { $p.HostIPv4 = '192.168.253.01' }
    'different-subnet' { $p.GuestIPv4 = '192.168.253.10' }
    'same-ip' { $p.GuestIPv4 = $p.HostIPv4 }
    'network-ip' { $p.GuestIPv4 = '192.168.253.0' }
    'broadcast-ip' { $p.GuestIPv4 = '192.168.253.7' }
    'prefix' { $p.PrefixLength = 24 }
    'multicast-mac' { $p.GuestMAC = '01155D010203' }
    'zero-mac' { $p.GuestMAC = '000000000000' }
    'mac-wildcard' { $p.GuestMAC = '00155D0102*3' }
    'mac-control' { $p.GuestMAC += "`n" }
    'private-10' { $p.HostIPv4 = '10.0.0.1'; $p.GuestIPv4 = '10.0.0.2' }
    'private-172' { $p.HostIPv4 = '172.16.0.1'; $p.GuestIPv4 = '172.16.0.2' }
  }
  function Get-VM {
    [CmdletBinding()]param($Name)
    Assert-Test ($Name -ceq $p.VMName) 'wrong VM target'
    if ($Case -eq 'absent') { Write-Error 'absent' -Category ObjectNotFound -ErrorAction Stop }
    return $vm
  }
  function Get-VMSwitch {
    [CmdletBinding()]param($Name)
    Assert-Test ($Name -ceq $p.SwitchName) 'wrong switch target'
    $type = 'Internal'; if ($Case -eq 'external-switch') { $type = 'External' }
    return [pscustomobject]@{ Name = $Name; Id = 'switch-1'; SwitchType = $type }
  }
  function Get-VMNetworkAdapter {
    [CmdletBinding()]param($VM)
    Assert-Test ([object]::ReferenceEquals($VM, $vm)) 'NIC query must use owned VM object'
    if ($Case -eq 'multi-nic') { return @($nic, $nic) }
    if ($Case -eq 'no-nic') { return }
    if ($Case -eq 'wrong-switch') { $nic.SwitchName = 'business' }
    if ($Case -eq 'wrong-switch-id') { $nic.SwitchId = 'other-switch' }
    if ($events.Count -gt 0 -and $Case -eq 'tamper-guard') { $nic.DhcpGuard = 'Off' }
    if ($events.Count -gt 0 -and $Case -eq 'tamper-mac') { $nic.MacAddress = '00155D998877' }
    if ($events.Count -gt 0 -and $Case -eq 'tamper-dynamic') { $nic.DynamicMacAddressEnabled = $true }
    return $nic
  }
  function Get-VMNetworkAdapterAcl {
    [CmdletBinding()]param($VMNetworkAdapter)
    if ($Case -eq 'legacy-acl') { return [pscustomobject]@{ Action = 'Allow' } }
  }
  function Get-VMNetworkAdapterExtendedAcl {
    [CmdletBinding()]param($VMNetworkAdapter)
    Assert-Test ([object]::ReferenceEquals($VMNetworkAdapter, $nic)) 'ACL query must use this NIC'
    if ($Case -eq 'existing-acl' -and $events.Count -eq 0) { return [pscustomobject]@{ Action = 'Allow' } }
    if ($rules.Count -eq 3) {
      $readbacks.Add('attempt')
      Invoke-Fault 'readback' 'before'
      $null = $rules.ToArray()
      $readbacks.Add('obtained')
      # Reads do not mutate ACLs; "after" means the provider obtained its result before throwing.
      Invoke-Fault 'readback' 'after'
      $allow = $rules[2]
      switch ($Case) {
        'tamper-ip' { $allow.RemoteIPAddress = '192.168.253.0/29' }
        'tamper-port' { $allow.LocalPort = '1-65535' }
        'tamper-protocol' { $allow.Protocol = 'Any' }
        'tamper-direction' { $allow.Direction = 'Outbound' }
        'tamper-weight' { $allow.Weight = 1 }
        'tamper-stateful' { $allow.Stateful = $false }
        'tamper-timeout' { $allow.IdleSessionTimeout = 0 }
        'tamper-remote-port' { $allow.RemotePort = '22' }
        'tamper-isolation' { $allow.IsolationID = 1 }
        'tamper-deny' { $rules[0].RemoteIPAddress = '0.0.0.0/0' }
        'tamper-count' { return @($rules.ToArray()) + @($allow) }
        'missing-field' { $allow.PSObject.Properties.Remove('Stateful') }
        'normalized' {
          $allow.LocalIPAddress = $p.GuestIPv4; $allow.RemoteIPAddress = $p.HostIPv4
          $allow.Protocol = '6'; $allow.LocalPort = '22-22'
          $rules[0].Protocol = 'ANY'; $rules[0].LocalPort = '*'
        }
      }
    }
    return $rules.ToArray()
  }
  function Set-VMNetworkAdapter {
    [CmdletBinding()]param($VMNetworkAdapter, $StaticMacAddress, $MacAddressSpoofing, $DhcpGuard, $RouterGuard)
    Assert-Test ([object]::ReferenceEquals($VMNetworkAdapter, $nic)) 'guard write must use this NIC'
    $events.Add('guards')
    Invoke-Fault 'guard' 'before'
    $nic.MacAddress = $StaticMacAddress; $nic.DynamicMacAddressEnabled = $false
    $nic.MacAddressSpoofing = $MacAddressSpoofing; $nic.DhcpGuard = $DhcpGuard; $nic.RouterGuard = $RouterGuard
    Invoke-Fault 'guard' 'after'
  }
  function Add-VMNetworkAdapterExtendedAcl {
    [CmdletBinding()]param($VMNetworkAdapter, $Direction, $Action, $Weight, $LocalIPAddress, $RemoteIPAddress, $Protocol, $LocalPort, $RemotePort, [bool]$Stateful, [int]$IdleSessionTimeout)
    Assert-Test ([object]::ReferenceEquals($VMNetworkAdapter, $nic)) 'ACL write must use this NIC'
    $events.Add($Action + ':' + $Direction)
    $stage = switch ($Action + ':' + $Direction) {
      'Deny:Inbound' { 'deny1' }
      'Deny:Outbound' { 'deny2' }
      'Allow:Inbound' { 'allow' }
      default { throw 'unexpected ACL write' }
    }
    Invoke-Fault $stage 'before'
    if ($Case -eq 'write-failure') { throw 'injected ACL write failure' }
    $rules.Add([pscustomobject]@{
      Direction = $Direction; Action = $Action; Weight = $Weight
      LocalIPAddress = $LocalIPAddress; RemoteIPAddress = $RemoteIPAddress
      Protocol = $Protocol; LocalPort = $LocalPort; RemotePort = $RemotePort
      Stateful = $Stateful; IdleSessionTimeout = $IdleSessionTimeout
      IsolationID = 0; IsTemplate = $false; IsDeleted = $false
    })
    Invoke-Fault $stage 'after'
  }
  function Start-VM { $events.Add('FORBIDDEN-START'); throw 'forbidden Start-VM' }
  function Invoke-Expression { throw 'forbidden Invoke-Expression' }
  function Remove-VMNetworkAdapterExtendedAcl { $events.Add('FORBIDDEN-REMOVE'); throw 'must not remove existing ACLs' }
  function Add-VMNetworkAdapterAcl { $events.Add('FORBIDDEN-LEGACY-ADD'); throw 'must not add legacy fallback ACLs' }
  function Remove-VMNetworkAdapterAcl { $events.Add('FORBIDDEN-REMOVE'); throw 'must not remove legacy ACLs' }
  $failure = $null; $output = @()
  try { $output = @(& $target @p) } catch { $failure = $_.Exception.Message }
  if ($Case -in @('good', 'normalized', 'private-10', 'private-172')) {
    Assert-Test ($null -eq $failure) ('unexpected failure: ' + $failure)
    Assert-Test (($events -join ',') -eq 'guards,Deny:Inbound,Deny:Outbound,Allow:Inbound') 'guards and two denies must precede allow'
    Assert-Test ($output -contains 'network_state=configured') 'missing verified result'
    Assert-Test ($rules[2].LocalIPAddress -in @($p.GuestIPv4, ($p.GuestIPv4 + '/32'))) 'allow local must be guest/32'
    Assert-Test ($rules[2].RemoteIPAddress -in @($p.HostIPv4, ($p.HostIPv4 + '/32'))) 'allow remote must be host/32'
    Assert-Test ($rules[2].Weight -eq 1000 -and $rules[2].Stateful -and $rules[2].IdleSessionTimeout -eq 1800) 'stateful allow parameters differ'
  } else {
    Assert-Test ($null -ne $failure) ('must refuse ' + $Case)
    Assert-Test ($output -notcontains 'network_state=configured') 'failure must not claim configured'
    if ($Case -like 'fault-*') {
      $parts = $Case.Split('-'); $stage = $parts[1]; $phase = $parts[2]
      Assert-Test ($failure -ceq ('injected ' + $stage + ' ' + $phase + ' failure')) 'injected error must propagate unchanged'
      $sequence = @('guards', 'Deny:Inbound', 'Deny:Outbound', 'Allow:Inbound')
      $index = @{ guard = 0; deny1 = 1; deny2 = 2; allow = 3; readback = 4 }[$stage]
      $last = [math]::Min($index, 3)
      Assert-Test (($events -join ',') -ceq ($sequence[0..$last] -join ',')) 'failure must stop writes immediately; no rollback or extra allow'
      $expectedRules = if ($stage -eq 'readback') { 3 } else { [math]::Max(0, $index - 1 + [int]($phase -eq 'after')) }
      Assert-Test ($rules.Count -eq $expectedRules) 'partial ACL side effects must be observable, not rolled back'
      $guardApplied = $stage -ne 'guard' -or $phase -eq 'after'
      Assert-Test ($nic.DynamicMacAddressEnabled -eq (-not $guardApplied)) 'guard side effect differs'
      $expectedSpoof = if ($guardApplied) { 'Off' } else { 'On' }
      $expectedGuard = if ($guardApplied) { 'On' } else { 'Off' }
      Assert-Test ($nic.MacAddressSpoofing -ceq $expectedSpoof -and $nic.DhcpGuard -ceq $expectedGuard -and
        $nic.RouterGuard -ceq $expectedGuard) 'guard fields must reflect the injected side effect boundary'
      Assert-Test ($nic.MacAddress -ceq $(if ($guardApplied) { $p.GuestMAC } else { '00155D998877' })) 'MAC side effect differs'
      $expectedReadback = if ($stage -ne 'readback') { '' } elseif ($phase -eq 'before') { 'attempt' } else { 'attempt,obtained' }
      Assert-Test (($readbacks -join ',') -ceq $expectedReadback) 'readback injection point not reached as expected'
    } elseif ($Case -like 'tamper-*' -or $Case -eq 'missing-field') {
      Assert-Test ($failure -like 'refused:*') ('readback must explicitly refuse, got: ' + $failure)
      Assert-Test ($events.Count -eq 4) 'readback rejection must follow real script configuration'
    } elseif ($Case -eq 'write-failure') {
      Assert-Test ($failure -eq 'injected ACL write failure') 'write error must propagate'
      Assert-Test (($events -join ',') -eq 'guards,Deny:Inbound') 'stop immediately on failed deny'
    } else {
      Assert-Test ($failure -like 'refused:*') ('guard must explicitly refuse, got: ' + $failure)
      Assert-Test ($events.Count -eq 0) 'preflight failure must not mutate'
    }
  }
  Assert-Test (-not $events.Contains('FORBIDDEN-START')) 'must never start VM'
  Assert-Test (-not $events.Contains('FORBIDDEN-REMOVE')) 'must never remove ACLs for rollback'
  Assert-Test (-not $events.Contains('FORBIDDEN-LEGACY-ADD')) 'must never add fallback legacy ACLs'
  $expectedState = if ($Case -eq 'running') { 'Running' } else { 'Off' }
  Assert-Test ($vm.State -ceq $expectedState) 'script must not change VM power state; caller must destroy failed run, not retry it'
  foreach ($rule in $rules) {
    if ($rule.Action -ceq 'Allow' -and $Case -notlike 'tamper-*') {
      Assert-Test ($rule.Direction -ceq 'Inbound' -and $rule.LocalIPAddress -in @($p.GuestIPv4, ($p.GuestIPv4 + '/32')) -and
        $rule.RemoteIPAddress -in @($p.HostIPv4, ($p.HostIPv4 + '/32')) -and $rule.Protocol -in @('TCP', '6') -and
        $rule.LocalPort -in @('22', '22-22')) 'must not add broad allow rollback'
    }
  }
}
$cases = @('good', 'normalized', 'private-10', 'private-172', 'foreign', 'unowned', 'absent', 'running', 'multi-nic', 'no-nic', 'reserved-switch', 'business-switch', 'switch-control', 'switch-wildcard', 'external-switch', 'wrong-switch', 'wrong-switch-id', 'public-ip', 'ip-control', 'ip-wildcard', 'ip-short', 'ip-leading-zero', 'different-subnet', 'same-ip', 'network-ip', 'broadcast-ip', 'prefix', 'multicast-mac', 'zero-mac', 'mac-wildcard', 'mac-control', 'existing-acl', 'legacy-acl', 'write-failure', 'tamper-guard', 'tamper-mac', 'tamper-dynamic', 'tamper-ip', 'tamper-port', 'tamper-protocol', 'tamper-direction', 'tamper-weight', 'tamper-stateful', 'tamper-timeout', 'tamper-remote-port', 'tamper-isolation', 'tamper-deny', 'tamper-count', 'missing-field')
# Coverage of existing fail-fast behavior, not a caller Stop/Destroy integration test.
foreach ($stage in @('guard', 'deny1', 'deny2', 'allow', 'readback')) {
  foreach ($phase in @('before', 'after')) { $cases += 'fault-' + $stage + '-' + $phase }
}
$passed = 0; $failed = 0
foreach ($case in $cases) {
  try { Invoke-NetworkCase $case; $passed++; Write-Output ('PASS ' + $case) }
  catch { $failed++; Write-Output ('FAIL ' + $case + ': ' + $_.Exception.Message) }
}
try {
  Assert-Test (Test-Path -LiteralPath $target) 'network implementation missing'
  $tokens = $null; $errors = $null
  $ast = [System.Management.Automation.Language.Parser]::ParseFile($target, [ref]$tokens, [ref]$errors)
  Assert-Test ($errors.Count -eq 0) 'script parse errors'
  $bad = $ast.FindAll({ param($n)
    $n -is [System.Management.Automation.Language.CommandAst] -and
    (($null -eq $n.GetCommandName() -and -not (
      $n.InvocationOperator -eq [System.Management.Automation.Language.TokenKind]::Dot -and
      $n.CommandElements[0].Extent.Text -ceq '(Join-Path $PSScriptRoot ''_vm-common.ps1'')')) -or
      $n.GetCommandName() -match '^(Start-VM|Invoke-Expression|iex)$')
  }, $true)
  Assert-Test ($bad.Count -eq 0) 'dynamic or forbidden command in script'
  $passed++; Write-Output 'PASS AST-no-start-or-expression'
} catch { $failed++; Write-Output ('FAIL AST: ' + $_.Exception.Message) }
Write-Output ('Tests: {0} passed, {1} failed' -f $passed, $failed)
if ($failed) { exit 1 }
