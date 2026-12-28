# Exercise the packaged entry with a fake GUI. No Windows UI or installation runs.
$ErrorActionPreference = 'Stop'
$source = Get-Content -Raw -LiteralPath "$PSScriptRoot\entry.ps1"
$imports = @('. "$PSScriptRoot\install.ps1"','. "$PSScriptRoot\ui.ps1"')
foreach ($import in $imports) {
    if (!$source.Contains($import)) { throw 'Unexpected entry imports' }
    $source = $source.Replace($import,'')
}
$entry = [scriptblock]::Create($source.Replace('exit ','return '))

function Test-RunnerElevation { return $case -ne 'unelevated-installer' }
function Add-Type([string[]]$AssemblyName) { $trace.Assemblies = $AssemblyName }
function Invoke-RunnerGraphicalSetup([string]$Server,[bool]$SystemOperations,[string]$CodexExe) {
    $trace.Setup = $true
    $trace.Server = $Server
    $trace.System = $SystemOperations
    $trace.Codex = $CodexExe
    return $cases[$case]
}

$cases = [ordered]@{ default=100; 'opt-in'=100; withCodex=100; waiting=9; unavailable=11; 'unelevated-installer'=15 }
$site = 'http://127.0.0.1:18090'
$setup = 'C:\Setup Package\Setup.exe'
$path = 'C:\' + [char]0x5408 + [char]0x6210 + ' & test\Codex CLI\codex.exe'
$flag = '-desktop-codex-exe'
foreach ($bad in @($setup),@($site,'YES',$setup),@($site,'0',$setup,$flag),
    @($site,'0',$setup,'-other',$path),@($site,'0',$setup,$flag,''),@($site,'0',$setup,$flag,$path,$flag,$path)) {
    $trace = @{}
    $code = & $entry @bad
    if ($code -ne 2 -or $trace.Assemblies -or $trace.Setup) { throw "FAIL unexpected option code=$code" }
    'PASS reject unexpected arguments before GUI'
}
foreach ($case in $cases.Keys) {
    $trace = @{}
    $options = @($site, $(if ($case -eq 'opt-in') { '1' } else { '0' }), $setup)
    if ($case -eq 'withCodex') { $options += @($flag,$path) }
    $code = & $entry @options
    $opens = $case -ne 'unelevated-installer'
    if ($code -ne $cases[$case] -or [bool]$trace.Assemblies -ne $opens -or [bool]$trace.Setup -ne $opens) {
        throw "FAIL $case code=$code"
    }
    if ($opens -and ($trace.Server -cne $site -or $trace.System -ne ($case -eq 'opt-in') -or
        ($case -eq 'withCodex' -and $trace.Codex -cne $path) -or
        ($case -ne 'withCodex' -and $trace.Codex))) { throw "FAIL $case arguments" }
    "PASS $case code=$code"
}
