#Requires -Version 5.1
[CmdletBinding()]
param(
  [Parameter(Mandatory=$true)][string]$VMName,
  [Parameter(Mandatory=$true)][string]$RunID,
  [Parameter(Mandatory=$true)][string]$Workspace,
  [Parameter(Mandatory=$true)][string]$WorkspaceRoot
)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_vm-common.ps1')

function Read-SeedInput {
  param([IO.Stream]$Stream = [Console]::OpenStandardInput())
  $memory = New-Object IO.MemoryStream
  try {
    $buffer = New-Object byte[] 8192
    while (($count = $Stream.Read($buffer,0,$buffer.Length)) -gt 0) {
      if ($memory.Length + $count -gt 2MB) { throw 'invalid seed' }
      $memory.Write($buffer,0,$count)
    }
    $utf8 = New-Object Text.UTF8Encoding($false,$true)
    $text = $utf8.GetString($memory.ToArray())
    $stringToken = '"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"'
    $position = 0
    $result = New-Object 'Collections.Generic.Dictionary[string,string]' ([StringComparer]::Ordinal)
    $open = [regex]::Match($text,'\A[ \t\r\n]*\{[ \t\r\n]*')
    if (-not $open.Success) { throw 'invalid seed' }
    $position = $open.Length
    while ($true) {
      # Match from the current offset; never permit a skipped token or trailing object.
      $regex = New-Object Text.RegularExpressions.Regex ('\G('+$stringToken+')[ \t\r\n]*:[ \t\r\n]*('+$stringToken+')[ \t\r\n]*'), ([Text.RegularExpressions.RegexOptions]::None), ([TimeSpan]::FromSeconds(2))
      $pair = $regex.Match($text,$position)
      if (-not $pair.Success) { throw 'invalid seed' }
      $key = ConvertFrom-Json -InputObject $pair.Groups[1].Value
      $value = ConvertFrom-Json -InputObject $pair.Groups[2].Value
      if ($key -cnotin @('user_data','meta_data','network_config') -or $result.ContainsKey($key)) { throw 'invalid seed' }
      if ($utf8.GetByteCount($value) -gt 1MB) { throw 'invalid seed' }
      $result.Add($key,$value)
      $position = $pair.Index + $pair.Length
      if ($position -ge $text.Length) { throw 'invalid seed' }
      if ($text[$position] -eq '}') { $position++; break }
      if ($text[$position] -ne ',') { throw 'invalid seed' }
      $position++
      while ($position -lt $text.Length -and $text[$position] -cmatch '[ \t\r\n]') { $position++ }
    }
    if ($result.Count -ne 3 -or $text.Substring($position) -cnotmatch '\A[ \t\r\n]*\z') { throw 'invalid seed' }
    return ,$result
  } finally { $memory.Dispose() }
}

function Assert-SeedTree {
  param([string]$Path)
  $current = [IO.Path]::GetFullPath($Path)
  while ($current) {
    $item = Get-Item -LiteralPath $current -Force -ErrorAction Stop
    if (-not $item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'invalid tree' }
    $current = [IO.Path]::GetDirectoryName($current.TrimEnd('\','/'))
  }
}

function New-SeedDirectory {
  param([string]$Path)
  # CreateDirectory accepts existing paths; CreateDirectoryW must instead fail on collision.
  if (-not ('RunSeedNative' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class RunSeedNative {
 [DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
 public static extern bool CreateDirectory(string path, IntPtr security);
}
'@
  }
  if (-not [RunSeedNative]::CreateDirectory($Path,[IntPtr]::Zero)) { throw 'directory creation failed' }
}

function New-SeedSecurity {
  param([switch]$File)
  if ($File) { $acl = New-Object Security.AccessControl.FileSecurity }
  else { $acl = New-Object Security.AccessControl.DirectorySecurity }
  $acl.SetAccessRuleProtection($true,$false)
  $sids = @([Security.Principal.WindowsIdentity]::GetCurrent().User, (New-Object Security.Principal.SecurityIdentifier 'S-1-5-18'), (New-Object Security.Principal.SecurityIdentifier 'S-1-5-32-544'))
  foreach ($sid in $sids) {
    if ($File) { $rule = New-Object Security.AccessControl.FileSystemAccessRule($sid,'FullControl','Allow') }
    else { $rule = New-Object Security.AccessControl.FileSystemAccessRule($sid,'FullControl','ContainerInherit,ObjectInherit','None','Allow') }
    $acl.AddAccessRule($rule)
  }
  return $acl
}

function Protect-SeedDirectory {
  param([string]$Path)
  Set-Acl -LiteralPath $Path -AclObject (New-SeedSecurity) -ErrorAction Stop
}

function Write-SeedFile {
  param([string]$Path,[string]$Content)
  $bytes = (New-Object Text.UTF8Encoding($false,$true)).GetBytes($Content)
  $file = New-Object IO.FileStream($Path,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None)
  try { $file.Write($bytes,0,$bytes.Length) } finally { $file.Dispose() }
}

function New-SeedIso {
  param([string]$Directory,[string]$Path)
  $image=$null; $result=$null; $source=$null; $file=$null; $created=$false; $complete=$false
  try {
    if (-not ('RunSeedIsoStream' -as [type])) {
      Add-Type -TypeDefinition @'
using System;
using System.IO;
using System.Runtime.InteropServices;
using System.Runtime.InteropServices.ComTypes;
public static class RunSeedIsoStream {
 public static void Save(object source, Stream destination) {
  IStream stream=(IStream)source;
  IntPtr count=Marshal.AllocHGlobal(4);
  try {
   byte[] buffer=new byte[32768];
   while(true) {
    stream.Read(buffer,buffer.Length,count);
    int n=Marshal.ReadInt32(count);
    if(n==0) break;
    if(n<0 || n>buffer.Length) throw new IOException();
    destination.Write(buffer,0,n);
   }
  } finally { Marshal.FreeHGlobal(count); }
 }
}
'@
    }
    $image = New-Object -ComObject IMAPI2FS.MsftFileSystemImage
    $image.FileSystemsToCreate = 3
    $image.VolumeName = 'cidata'
    $image.Root.AddTree($Directory,$false)
    $result = $image.CreateResultImage()
    $source = $result.ImageStream
    $acl = New-SeedSecurity -File
    # ISO lives beside seed/, so its DACL must be applied atomically at creation too.
    if ($PSVersionTable.PSEdition -eq 'Core') {
      $file = [IO.FileSystemAclExtensions]::Create((New-Object IO.FileInfo $Path),[IO.FileMode]::CreateNew,[Security.AccessControl.FileSystemRights]::FullControl,[IO.FileShare]::None,32768,[IO.FileOptions]::None,$acl)
    } else {
      $file = New-Object IO.FileStream($Path,[IO.FileMode]::CreateNew,[Security.AccessControl.FileSystemRights]::FullControl,[IO.FileShare]::None,32768,[IO.FileOptions]::None,$acl)
    }
    $created=$true
    [RunSeedIsoStream]::Save($source,$file)
    $file.Flush()
    $complete=$true
  } finally {
    if ($file) { $file.Dispose() }
    foreach ($com in @($source,$result,$image)) {
      if ($com -and [Runtime.InteropServices.Marshal]::IsComObject($com)) { [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($com) }
    }
    if ($created -and -not $complete) { [IO.File]::Delete($Path) }
  }
}

function Set-SeedReadOnly {
  param([string]$Path)
  (Get-Item -LiteralPath $Path -Force -ErrorAction Stop).IsReadOnly=$true
}

function Remove-NewSeed {
  param([string]$Directory,[string]$Iso,[bool]$RemoveIso)
  if ($RemoveIso) {
    $item=Get-Item -LiteralPath $Iso -Force -ErrorAction Stop
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'invalid cleanup target' }
    $item.IsReadOnly=$false
    [IO.File]::Delete($Iso)
  }
  Assert-SeedTree -Path $Directory
  foreach ($name in @('user-data','meta-data','network-config')) {
    $path=Join-Path $Directory $name
    if (Test-Path -LiteralPath $path) {
      $item=Get-Item -LiteralPath $path -Force -ErrorAction Stop
      if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'invalid cleanup target' }
      [IO.File]::Delete($path)
    }
  }
  [IO.Directory]::Delete($Directory,$false)
}

function Invoke-MountRunSeed {
  param([string]$VMName,[string]$RunID,[string]$Workspace,[string]$WorkspaceRoot)
  $created=$false; $isoCreated=$false; $attachAttempted=$false; $detached=$true
  try {
    Assert-VMRunID -RunID $RunID
    $workspacePath=Assert-UnderRoot -Root $WorkspaceRoot -Path $Workspace -What 'workspace'
    $vmPath=Assert-UnderRoot -Root $workspacePath -Path (Join-Path $workspacePath 'vm') -What 'vm'
    $seed=Assert-UnderRoot -Root $workspacePath -Path (Join-Path $vmPath 'seed') -What 'seed'
    $iso=Assert-UnderRoot -Root $workspacePath -Path (Join-Path $vmPath 'seed.iso') -What 'iso'
    Assert-SeedTree -Path $vmPath
    $entries=@(Get-ChildItem -LiteralPath $vmPath -Force -ErrorAction Stop)
    if (@($entries | Where-Object { $_.Name -ieq 'seed' -or $_.Name -ieq 'seed.iso' }).Count -ne 0 -or (Test-Path -LiteralPath $seed) -or (Test-Path -LiteralPath $iso)) { throw 'existing media' }
    $vm=Get-OwnedVM -VMName $VMName -RunID $RunID
    if (-not $vm -or $vm.State -ne 'Off') { throw 'VM must be off' }
    if (@(Get-VMDvdDrive -VM $vm -ErrorAction Stop).Count -ne 0) { throw 'existing DVD' }
    $data=Read-SeedInput
    New-SeedDirectory -Path $seed
    $created=$true
    Protect-SeedDirectory -Path $seed
    Assert-SeedTree -Path $seed
    Write-SeedFile -Path (Join-Path $seed 'user-data') -Content $data['user_data']
    Write-SeedFile -Path (Join-Path $seed 'meta-data') -Content $data['meta_data']
    Write-SeedFile -Path (Join-Path $seed 'network-config') -Content $data['network_config']
    New-SeedIso -Directory $seed -Path $iso
    $isoCreated=$true
    Set-SeedReadOnly -Path $iso
    $vm=Get-OwnedVM -VMName $VMName -RunID $RunID
    if (-not $vm -or $vm.State -ne 'Off' -or @(Get-VMDvdDrive -VM $vm -ErrorAction Stop).Count -ne 0) { throw 'VM changed' }
    $attachAttempted=$true
    Add-VMDvdDrive -VM $vm -Path $iso -ErrorAction Stop | Out-Null
    $dvds=@(Get-VMDvdDrive -VM $vm -ErrorAction Stop)
    if ($dvds.Count -ne 1 -or $dvds[0].Path -cne $iso) { throw 'DVD verification failed' }
    Write-Output 'seed=attached'
    Write-Output ('run_id='+$RunID)
  } catch {
    if ($attachAttempted) {
      $detached=$false
      try {
        $owned=Get-OwnedVM -VMName $VMName -RunID $RunID
        if ($owned -and $owned.State -eq 'Off') {
          foreach ($dvd in @(Get-VMDvdDrive -VM $owned -ErrorAction Stop)) {
            if ($dvd.Path -ceq $iso) { Remove-VMDvdDrive -VMDvdDrive $dvd -ErrorAction Stop }
          }
          $detached=(@(Get-VMDvdDrive -VM $owned -ErrorAction Stop | Where-Object { $_.Path -ceq $iso }).Count -eq 0)
        }
      } catch { }
    }
    if ($created -and $detached) { try { Remove-NewSeed -Directory $seed -Iso $iso -RemoveIso $isoCreated } catch { } }
    throw 'refused: seed media operation failed'
  }
}

try { Invoke-MountRunSeed -VMName $VMName -RunID $RunID -Workspace $Workspace -WorkspaceRoot $WorkspaceRoot }
catch { Write-Output 'seed=refused'; exit 1 }
