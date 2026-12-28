# Run the entry prompts in memory with synthetic local users and no installation code.
$ErrorActionPreference = 'Stop'
$source = Get-Content -Raw -LiteralPath "$PSScriptRoot\entry.ps1"
$import = '. "$PSScriptRoot\install.ps1"'
if (!$source.Contains($import)) { throw 'unexpected entry imports' }
$entry = [scriptblock]::Create($source.Replace($import,'').Replace('exit ','return '))

function Test-RunnerElevation { return $case -ne 'unelevated-installer' }
function Read-Host($Prompt) {
    if ($Prompt -like 'Site *') { return 'https://example.invalid' }
    if ($Prompt -like 'Local desktop*') {
        if ($case -eq 'wildcard') { return 'fix*' }
        return 'fixture'
    }
    if ($case -eq 'opt-in') { return 'YES' }
    return ''
}
function Get-LocalUser($Name) {
    $trace.Lookup = $true
    [pscustomobject]@{ Name='fixture'; Enabled=($case -ne 'disabled'); SID=$fixtureSID }
}
function Get-LocalGroupMember($SID) {
    $trace.GroupLookup = $true
    if ($case -eq 'member') { return [pscustomobject]@{SID=$fixtureSID} }
}
function Invoke-RunnerSetup($Server,$DesktopUserSid,$ProgramFiles64,$ProgramData,[switch]$SystemOperations,[string]$DesktopCodexExe) {
    $trace.Setup = $true
    if ($PSBoundParameters.ContainsKey('DesktopCodexExe')) { $trace.Path = $DesktopCodexExe }
    $trace.SID = $DesktopUserSid
    $trace.System = $SystemOperations.IsPresent
    $code = switch ($case) { 'waiting' { 9 } 'unavailable' { 11 } default { 0 } }
    return @{code=$code}
}

$fixtureSID = [Security.Principal.SecurityIdentifier]::new('S-1-5-21-100-200-300-1001')
$cases = [ordered]@{member=100; standard=100; 'opt-in'=100; waiting=9; unavailable=11; disabled=2; wildcard=2; 'unelevated-installer'=15}
$path = 'C:\' + [char]0x5408 + [char]0x6210 + ' & test\Codex CLI\codex.exe'
$flag = '-desktop-codex-exe'
foreach ($bad in @($flag),@('-other',$path),@($flag,$path,$flag,$path),@($flag,$path,'-system-operations')) {
    $trace = @{}
    $code = & $entry 'Setup.exe' @bad 6>$null
    if ($code -ne 2 -or $trace.Lookup -or $trace.Setup) { throw "FAIL unexpected option code=$code" }
    'PASS reject unexpected arguments before lookup'
}
foreach ($case in $cases.Keys) {
    $trace = @{}
    $options = @('C:\Setup Package\Setup.exe')
    if ($case -eq 'member') { $options += @($flag,$path) }
    $code = & $entry @options 6>$null
    if (($case -eq 'member' -and $trace.Path -cne $path) -or
        ($case -ne 'member' -and $trace.ContainsKey('Path'))) { throw "FAIL $case path" }
    $setup = $cases[$case] -in 100,9,11
    if ($code -ne $cases[$case] -or $trace.GroupLookup -or
        [bool]$trace.Lookup -ne ($case -notin 'wildcard','unelevated-installer') -or
        [bool]$trace.Setup -ne $setup -or
        ($setup -and ($trace.SID -ne $fixtureSID.Value -or $trace.System -ne ($case -eq 'opt-in')))) {
        throw "FAIL $case code=$code groupLookup=$([bool]$trace.GroupLookup) setup=$([bool]$trace.Setup)"
    }
    "PASS $case code=$code setup=$([bool]$trace.Setup) system=$([bool]$trace.System)"
}
