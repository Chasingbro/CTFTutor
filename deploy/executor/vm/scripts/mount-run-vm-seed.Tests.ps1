#Requires -Version 5.1
$ErrorActionPreference = 'Stop'
$target = Join-Path $PSScriptRoot 'mount-run-vm-seed.ps1'
$passed = 0; $failed = 0
function Check($ok, $message) { if (-not $ok) { throw $message } }
function Test-Case($name, [scriptblock]$body) {
  try { & $body; $script:passed++; Write-Output "PASS $name" }
  catch { $script:failed++; Write-Output ("FAIL $name`: " + $_.Exception.Message) }
}
Test-Case 'implementation exists' { Check (Test-Path -LiteralPath $target) 'seed implementation missing' }
if (-not (Test-Path -LiteralPath $target)) { Write-Output "Tests: $passed passed, $failed failed"; exit 1 }
$tokens = $null; $errors = $null
$ast = [Management.Automation.Language.Parser]::ParseFile($target, [ref]$tokens, [ref]$errors)
if ($errors.Count) { throw 'seed script parse failure' }
. (Join-Path $PSScriptRoot '_vm-common.ps1')
foreach ($f in $ast.FindAll({ param($n) $n -is [Management.Automation.Language.FunctionDefinitionAst] }, $false)) {
  . ([scriptblock]::Create($f.Extent.Text))
}
function Parse-Seed([string]$text) {
  $stream = New-Object IO.MemoryStream(,[Text.Encoding]::UTF8.GetBytes($text))
  try { Read-SeedInput -Stream $stream } finally { $stream.Dispose() }
}
$valid = '{"user_data":"#cloud-config\n","meta_data":"instance-id: test","network_config":"version: 2"}'
Test-Case 'valid strings decoded' { $s = Parse-Seed $valid; Check ($s.user_data -eq "#cloud-config`n") 'wrong decoding' }
foreach ($case in @(
  @{n='unknown'; j=$valid.Replace('"user_data"','"other"')},
  @{n='duplicate'; j=$valid.Replace('{','{"user_data":"x",')},
  @{n='case mismatch'; j=$valid.Replace('user_data','User_data')},
  @{n='missing'; j='{"user_data":"a"}'},
  @{n='nonstring'; j=$valid.Replace('"version: 2"','null')},
  @{n='extra json'; j=$valid+' {}'},
  @{n='trailing comma'; j=$valid.Replace('}',',}')},
  @{n='file limit'; j=$valid.Replace('#cloud-config\n',('a' * (1MB+1)))},
  @{n='total limit'; j=(' ' * (2MB+1))},
  @{n='invalid escape'; j=$valid.Replace('version: 2','\q')}
)) {
  $c = $case
  Test-Case $c.n { $refused=$false; try { $null=Parse-Seed $c.j } catch { $refused=$true }; Check $refused 'invalid input accepted' }
}
function Invoke-MediaCase($case) {
  $script:events = New-Object 'Collections.Generic.List[string]'
  $script:dvds = @(); $script:state = 'Off'; $script:foreign = $false
  $script:existing = $false; $script:reparse = $false
  if ($case -eq 'running') { $script:state='Running' }
  if ($case -eq 'foreign') { $script:foreign=$true }
  if ($case -eq 'existing') { $script:existing=$true }
  function Get-ChildItem { [CmdletBinding()]param($LiteralPath,[switch]$Force)
    if ($case -in @('existing','dangling')) { [pscustomobject]@{Name='seed'} }
  }
  if ($case -eq 'reparse') { $script:reparse=$true }
  if ($case -eq 'dvd') { $script:dvds=@([pscustomobject]@{Path='unknown.iso'}) }
  $p=@{VMName='ctftutor-vm-u10-0123456789ab';RunID='seed-test';WorkspaceRoot='D:\fake';Workspace='D:\fake\run'}
  if ($case -eq 'path') { $p.Workspace='D:\outside' }
  function Get-VM { [CmdletBinding()]param($Name)
    $id='seed-test'; if ($script:foreign) {$id='other'}
    [pscustomobject]@{State=$script:state;Notes=(New-OwnedVMNotes $id)}
  }
  function Read-SeedInput { @{user_data='u';meta_data='m';network_config='n'} }
  function Assert-SeedTree { param($Path) if ($script:reparse) {throw 'reparse'} }
  function Test-Path { param($LiteralPath) return $script:existing }
  function New-SeedDirectory { param($Path) $script:events.Add('mkdir') }
  function Protect-SeedDirectory { param($Path) $script:events.Add('acl') }
  function Write-SeedFile { param($Path,$Content) $script:events.Add('write') }
  function New-SeedIso { param($Directory,$Path) $script:events.Add('iso'); if ($case -eq 'iso-failure') {throw 'private detail'} }
  function Set-SeedReadOnly { param($Path) $script:events.Add('readonly') }
  function Remove-NewSeed { param($Directory,$Iso,$RemoveIso) $script:events.Add('cleanup:'+ $RemoveIso) }
  function Get-VMDvdDrive { [CmdletBinding()]param($VM) return $script:dvds }
  function Add-VMDvdDrive { [CmdletBinding()]param($VM,$Path)
    $script:events.Add('attach'); $script:dvds=@([pscustomobject]@{Path=$Path})
    if ($case -eq 'attach-failure') { throw 'private detail' }
  }
  function Remove-VMDvdDrive { [CmdletBinding()]param($VMDvdDrive) $script:events.Add('detach'); $script:dvds=@() }
  function Start-VM { throw 'FORBIDDEN Start-VM' }
  $failure=$null; $output=@()
  try { $output=@(Invoke-MountRunSeed @p) } catch { $failure=$_.Exception.Message }
  if ($case -eq 'success') {
    Check (-not $failure) 'success rejected'
    Check (($script:events -join ',') -eq 'mkdir,acl,write,write,write,iso,readonly,attach') 'unsafe creation order'
    Check (($output -join ',') -eq 'seed=attached,run_id=seed-test') 'unexpected output'
  } else {
    Check ($failure -eq 'refused: seed media operation failed') 'error leaked details or not refused'
    if ($case -eq 'attach-failure') { Check (($script:events -join ',') -match 'attach,detach,cleanup:True$') 'attach rollback missing' }
    elseif ($case -eq 'iso-failure') { Check (($script:events -join ',') -match 'iso,cleanup:False$') 'ISO rollback missing' }
    else { Check ($script:events.Count -eq 0) 'guard mutated existing data' }
  }
  Check ($script:state -ne 'Running' -or $case -eq 'running') 'VM was started'
}
foreach ($case in @('success','foreign','running','path','existing','dangling','reparse','dvd','attach-failure','iso-failure')) {
  $c=$case; Test-Case $c { Invoke-MediaCase $c }
}
Test-Case 'DACL contains only three authorized identities' {
  $acl=New-SeedSecurity
  Check $acl.AreAccessRulesProtected 'inheritance not disabled'
  $rules=@($acl.GetAccessRules($true,$true,[Security.Principal.SecurityIdentifier]))
  $expected=@([Security.Principal.WindowsIdentity]::GetCurrent().User.Value,'S-1-5-18','S-1-5-32-544') | Select-Object -Unique
  Check ($rules.Count -eq $expected.Count) 'unexpected rule count'
  foreach($r in $rules) {
    Check ($r.IdentityReference.Value -in $expected) 'unexpected SID'
    Check ($r.FileSystemRights -eq [Security.AccessControl.FileSystemRights]::FullControl) 'not full control'
    Check (-not $r.IsInherited) 'inherited permission'
  }
}
Test-Case 'create-new UTF8 without BOM preserves existing file' {
  $dir=Join-Path ([IO.Path]::GetTempPath()) ('seed-test-'+[guid]::NewGuid().ToString('N'))
  [void][IO.Directory]::CreateDirectory($dir)
  try {
    $path=Join-Path $dir 'user-data'
    Write-SeedFile -Path $path -Content 'nonsecret-test'
    $bytes=[IO.File]::ReadAllBytes($path)
    Check ([Text.Encoding]::UTF8.GetString($bytes) -eq 'nonsecret-test') 'wrong encoding'
    $refused=$false
    try { Write-SeedFile -Path $path -Content 'overwrite' } catch { $refused=$true }
    Check $refused 'existing file overwritten'
    Check ([IO.File]::ReadAllText($path) -eq 'nonsecret-test') 'existing contents changed'
  } finally {
    if ([IO.File]::Exists((Join-Path $dir 'user-data'))) { [IO.File]::Delete((Join-Path $dir 'user-data')) }
    [IO.Directory]::Delete($dir)
  }
}
Test-Case 'no startup or external commands' {
  $commands=$ast.FindAll({param($n) $n -is [Management.Automation.Language.CommandAst]},$true)
  foreach($c in $commands) { Check ($c.GetCommandName() -notin @('Start-VM','Start-Process','Invoke-Expression','powershell','cmd','curl')) 'forbidden command' }
  Check ($ast.ParamBlock.Parameters.Count -eq 4) 'unexpected public parameters'
}
Write-Output "Tests: $passed passed, $failed failed"
if ($failed) { exit 1 }
