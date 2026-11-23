#Requires -Version 5.1
<#
.SYNOPSIS
  Seal an owned, stopped run VM NIC using trusted deployment network values.
.DESCRIPTION
  Does not configure host/guest IPs or start the VM. SwitchName must identify a
  deployment-registered dedicated Internal switch, never caller task input.
  Existing ACLs are refused, not removed. -ModelForwardPort (only 3425) adds one
  stateful outbound rule for guest->host on that port; every other outbound
  destination stays denied. Any configuration/readback error is
  terminal for this run: the caller must Stop/Destroy it, never start it or retry
  configuration in place. A cmdlet may apply side effects before throwing, so
  a failed run is not sealed even if it remains Off; no permissive rollback or
  script-owned cleanup is attempted. Provision a new run after fixing the cause.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$VMName,
  [Parameter(Mandatory = $true)][string]$RunID,
  [Parameter(Mandatory = $true)][string]$SwitchName,
  [Parameter(Mandatory = $true)][string]$HostIPv4,
  [Parameter(Mandatory = $true)][string]$GuestIPv4,
  [Parameter(Mandatory = $true)][string]$GuestMAC,
  [int]$PrefixLength = 29,
  [int]$ModelForwardPort = 0
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
. (Join-Path $PSScriptRoot '_vm-common.ps1')

function Convert-PrivateIPv4([string]$Value) {
  if ($Value -cnotmatch '\A(?:0|[1-9][0-9]{0,2})(?:\.(?:0|[1-9][0-9]{0,2})){3}\z') {
    throw 'refused: expected canonical private IPv4'
  }
  $parts = @($Value.Split('.') | ForEach-Object { [int]$_ })
  if (@($parts | Where-Object { $_ -gt 255 }).Count -gt 0 -or -not (
    $parts[0] -eq 10 -or ($parts[0] -eq 172 -and $parts[1] -ge 16 -and $parts[1] -le 31) -or
    ($parts[0] -eq 192 -and $parts[1] -eq 168))) { throw 'refused: expected private IPv4' }
  if (($parts[3] % 8) -in @(0, 7)) { throw 'refused: /29 network or broadcast address' }
  return ([uint32]$parts[0] * 16777216 + [uint32]$parts[1] * 65536 + [uint32]$parts[2] * 256 + [uint32]$parts[3])
}

function Assert-NetworkNIC($OwnedVM, $ExpectedSwitch) {
  if ($null -eq $OwnedVM -or [string]$OwnedVM.State -cne 'Off') { throw 'refused: owned VM must exist and be Off' }
  $adapters = @(Get-VMNetworkAdapter -VM $OwnedVM -ErrorAction Stop)
  if ($adapters.Count -ne 1) { throw 'refused: VM must have exactly one NIC' }
  $adapter = $adapters[0]
  if ([string]$adapter.SwitchName -cne $SwitchName -or [string]$adapter.SwitchId -ne [string]$ExpectedSwitch.Id) {
    throw 'refused: NIC must use the registered dedicated Internal switch'
  }
  return $adapter
}

function Test-AllMatch([object]$Value) {
  # Only known whole-domain spellings; IPv4-only 0.0.0.0/0 is not all IP.
  return ([string]$Value -in @('', '*', 'Any'))
}
function Test-HostMatch([object]$Value, [string]$Address) {
  return ([string]$Value -ceq $Address -or [string]$Value -ceq ($Address + '/32'))
}
function Assert-ACLReadback($Adapter, [int]$ExpectedCount, [int]$ForwardPort) {
  $acl = @(Get-VMNetworkAdapterExtendedAcl -VMNetworkAdapter $Adapter -ErrorAction Stop)
  if ($acl.Count -ne $ExpectedCount) { throw ('refused: expected exactly ' + $ExpectedCount + ' extended ACLs') }
  $seen = @{}
  foreach ($rule in $acl) {
    foreach ($field in @('Direction', 'Action', 'Weight', 'LocalIPAddress', 'RemoteIPAddress', 'LocalPort', 'RemotePort', 'Protocol', 'Stateful', 'IdleSessionTimeout', 'IsolationID', 'IsTemplate', 'IsDeleted')) {
      if ($null -eq $rule.PSObject.Properties[$field]) { throw ('refused: missing ACL field ' + $field) }
    }
    $key = [string]$rule.Action + ':' + [string]$rule.Direction
    if ($seen.ContainsKey($key)) { throw 'refused: duplicate ACL direction/action' }
    $seen[$key] = $true
    if ($rule.IsolationID -ne 0 -or $rule.IsTemplate -isnot [bool] -or $rule.IsTemplate -or
      $rule.IsDeleted -isnot [bool] -or $rule.IsDeleted -or $rule.Stateful -isnot [bool]) {
      throw 'refused: unexpected ACL metadata'
    }
    if ($key -cin @('Deny:Inbound', 'Deny:Outbound')) {
      if ($rule.Weight -ne 1 -or $rule.Stateful -or $rule.IdleSessionTimeout -ne 0 -or
        -not (Test-AllMatch $rule.LocalIPAddress) -or -not (Test-AllMatch $rule.RemoteIPAddress) -or
        -not (Test-AllMatch $rule.LocalPort) -or -not (Test-AllMatch $rule.RemotePort) -or
        -not (Test-AllMatch $rule.Protocol)) { throw 'refused: default deny readback differs' }
    } elseif ($key -ceq 'Allow:Inbound') {
      if ($rule.Weight -ne 1000 -or -not $rule.Stateful -or $rule.IdleSessionTimeout -ne 1800 -or
        -not (Test-HostMatch $rule.LocalIPAddress $GuestIPv4) -or
        -not (Test-HostMatch $rule.RemoteIPAddress $HostIPv4) -or
        [string]$rule.Protocol -notin @('TCP', '6') -or [string]$rule.LocalPort -notin @('22', '22-22') -or
        -not (Test-AllMatch $rule.RemotePort)) { throw 'refused: SSH allow readback differs' }
    } elseif ($key -ceq 'Allow:Outbound' -and $ForwardPort -ne 0) {
      # 唯一额外放行：guest 只能作为客户端连宿主的中继端口，且必须是 stateful TCP。
      if ($rule.Weight -ne 1000 -or -not $rule.Stateful -or $rule.IdleSessionTimeout -ne 1800 -or
        -not (Test-HostMatch $rule.LocalIPAddress $GuestIPv4) -or
        -not (Test-HostMatch $rule.RemoteIPAddress $HostIPv4) -or
        [string]$rule.Protocol -notin @('TCP', '6') -or
        [string]$rule.RemotePort -notin @([string]$ForwardPort, ([string]$ForwardPort + '-' + [string]$ForwardPort)) -or
        -not (Test-AllMatch $rule.LocalPort)) { throw 'refused: model forward allow readback differs' }
    } else { throw 'refused: unexpected ACL direction/action' }
  }
  if (@(Get-VMNetworkAdapterAcl -VMNetworkAdapter $Adapter -ErrorAction Stop).Count -ne 0) {
    throw 'refused: unexpected legacy ACL at readback'
  }
}

Assert-VMName -VMName $VMName
Assert-VMRunID -RunID $RunID
if ([string]::IsNullOrWhiteSpace($SwitchName) -or $SwitchName -match '[\x00-\x1f\x7f\[\]]' -or $SwitchName -cne $SwitchName.Trim()) {
  throw 'refused: unsafe switch name'
}
Assert-InternalSwitchName -SwitchName $SwitchName
if ($PrefixLength -ne 29) { throw 'refused: only /29 supported' }
if ($ModelForwardPort -ne 0 -and $ModelForwardPort -ne 3425) { throw 'refused: only the fixed model forward port is supported' }
$expectedAcls = 3
if ($ModelForwardPort -ne 0) { $expectedAcls = 4 }
$hostAddress = Convert-PrivateIPv4 $HostIPv4
$guestAddress = Convert-PrivateIPv4 $GuestIPv4
if ($hostAddress -eq $guestAddress -or [math]::Floor($hostAddress / 8) -ne [math]::Floor($guestAddress / 8)) {
  throw 'refused: host and guest must be different addresses in the same /29'
}
if ($GuestMAC -cnotmatch '\A[0-9A-Fa-f]{12}\z' -or $GuestMAC -eq '000000000000' -or
  ([Convert]::ToInt32($GuestMAC.Substring(0, 2), 16) -band 1) -ne 0) { throw 'refused: expected fixed unicast MAC' }
$GuestMAC = $GuestMAC.ToUpperInvariant()
$vm = Get-OwnedVM -VMName $VMName -RunID $RunID
if ($null -eq $vm -or [string]$vm.State -cne 'Off') { throw 'refused: owned VM must exist and be Off' }
$switches = @(Get-VMSwitch -Name $SwitchName -ErrorAction Stop)
if ($switches.Count -ne 1 -or [string]$switches[0].Name -cne $SwitchName -or
  [string]$switches[0].SwitchType -cne 'Internal' -or [string]::IsNullOrWhiteSpace([string]$switches[0].Id)) {
  throw 'refused: expected registered dedicated Internal switch'
}
$nic = Assert-NetworkNIC $vm $switches[0]
if (@(Get-VMNetworkAdapterExtendedAcl -VMNetworkAdapter $nic -ErrorAction Stop).Count -ne 0 -or
  @(Get-VMNetworkAdapterAcl -VMNetworkAdapter $nic -ErrorAction Stop).Count -ne 0) {
  throw 'refused: existing ACLs must be reviewed, not overwritten'
}
Set-VMNetworkAdapter -VMNetworkAdapter $nic -StaticMacAddress $GuestMAC -MacAddressSpoofing Off -DhcpGuard On -RouterGuard On -ErrorAction Stop
# Direction is relative to VM; unqualified denies include IPv4 and IPv6.
# The stateful idle timeout must not expire before the platform run deadline
# (30 min), or a worker waiting on a model reply loses its session; the executor
# also sends OpenSSH keepalives every 30s.
Add-VMNetworkAdapterExtendedAcl -VMNetworkAdapter $nic -Direction Inbound -Action Deny -Weight 1 -ErrorAction Stop
Add-VMNetworkAdapterExtendedAcl -VMNetworkAdapter $nic -Direction Outbound -Action Deny -Weight 1 -ErrorAction Stop
Add-VMNetworkAdapterExtendedAcl -VMNetworkAdapter $nic -Direction Inbound -Action Allow -Weight 1000 -LocalIPAddress ($GuestIPv4 + '/32') -RemoteIPAddress ($HostIPv4 + '/32') -Protocol TCP -LocalPort 22 -Stateful $true -IdleSessionTimeout 1800 -ErrorAction Stop
if ($ModelForwardPort -ne 0) {
  # 只允许 guest 作为客户端连宿主中继端口；不写 RemoteIP 通配，也不加第二条。
  Add-VMNetworkAdapterExtendedAcl -VMNetworkAdapter $nic -Direction Outbound -Action Allow -Weight 1000 -LocalIPAddress ($GuestIPv4 + '/32') -RemoteIPAddress ($HostIPv4 + '/32') -Protocol TCP -RemotePort $ModelForwardPort -Stateful $true -IdleSessionTimeout 1800 -ErrorAction Stop
}

$verifiedVM = Get-OwnedVM -VMName $VMName -RunID $RunID
$verifiedNIC = Assert-NetworkNIC $verifiedVM $switches[0]
if ([string]$verifiedNIC.Id -ne [string]$nic.Id -or [string]::IsNullOrWhiteSpace([string]$verifiedNIC.Id) -or
  [string]$verifiedNIC.MacAddress -ine $GuestMAC -or
  $verifiedNIC.DynamicMacAddressEnabled -isnot [bool] -or $verifiedNIC.DynamicMacAddressEnabled -or
  [string]$verifiedNIC.MacAddressSpoofing -cne 'Off' -or [string]$verifiedNIC.DhcpGuard -cne 'On' -or
  [string]$verifiedNIC.RouterGuard -cne 'On') { throw 'refused: NIC guard/MAC readback differs' }
Assert-ACLReadback $verifiedNIC $expectedAcls $ModelForwardPort
Write-Output ('vm_name=' + $VMName)
Write-Output ('run_id=' + $RunID)
Write-Output 'network_state=configured'
