# Offline. Never call the package, Runner, SCM, Task Scheduler or ACL tools.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Payload,
    [Parameter(Mandatory)][string]$Revision,
    [Parameter(Mandatory)][string]$MakeNSIS,
    [Parameter(Mandatory)][string]$OutputDirectory
)
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\install.ps1"

function Assert-Case($Condition, $Label) {
    if (!$Condition) { throw "FAIL $Label" }
    Write-Output "PASS $Label"
}
$settings = @{
    ProgramFiles64='C:\Program Files'
    ProgramData='C:\Shared Data'
    Server='https://example.invalid:8443/'
}
foreach ($bad in 'http://example.invalid','https://u:p@example.invalid','https://example.invalid/x',
    'https://example.invalid?token=x','https://example.invalid#x','https://example.invalid" -direct','https://example.invalid:0') {
    $invalid = $settings.Clone()
    $invalid.Server = $bad
    $result = Invoke-RunnerSetup @invalid -Step { throw 'unexpected' }
    Assert-Case ($result.code -eq 2 -and $result.stage -eq 'configuration') 'reject invalid origin'
}
$paths = @{ Bin="$PSScriptRoot\build.ps1"; Data="$PSScriptRoot\test.ps1" }
Assert-Case ((Test-RunnerConflicts $paths @() @()) -eq 2) 'existing program path'
$paths.Bin = "$PSScriptRoot\missing-bin"
Assert-Case ((Test-RunnerConflicts $paths @() @()) -eq 2) 'existing data path'
$paths.Data = "$PSScriptRoot\missing-data"
Assert-Case ((Test-RunnerConflicts $paths @() @()) -eq 0) 'empty inventory'
foreach ($name in 'agentflowrunner','AgentFlowRunnerWorker') {
    Assert-Case ((Test-RunnerConflicts $paths @($name) @()) -eq 2) "conflict $name"
}
Assert-Case ((Test-RunnerConflicts $paths @() @('AgentFlowRunnerDesktop')) -eq 2) 'desktop conflict'
Assert-Case ((Invoke-LocalSetupStep contract $null $null) -eq 8) 'local contract closed'

$order = 'inventory','contract','protectedFiles','install','permissions','binding','start','status'
foreach ($enabled in $false,$true) {
    $seen = @{}
    $result = Invoke-RunnerSetup @settings -SystemOperations:$enabled -Step {
        param($stage,$layout,$argv)
        $seen[$stage] = $argv -join '|'
        $seen.runner = $layout.Runner
        0
    }
    $expected = 'service|install|-server|https://example.invalid:8443|-state|C:\Shared Data\TiyLoop\Runner\Control\state.json|-workspace|C:\Shared Data\TiyLoop\Runner\Work|-auto-update=false'
    if ($enabled) { $expected += '|-system-operations' }
    Assert-Case ($seen.install -ceq $expected -and $seen.runner -ceq 'C:\Program Files\TiyLoop\Runner\agentflow-runner.exe') "install argv system=$enabled"
    Assert-Case ($seen.start -ceq 'service|start' -and $seen.status -ceq 'service|status|-timeout|90s') 'bounded status'
    Assert-Case ($result.code -eq 8 -and $result.stage -eq 'readiness' -and
        ($result.completed -join ',') -eq ($order -join ',')) 'heartbeat alone cannot pass'
}
foreach ($failure in $order) {
    $calls = [Collections.Generic.List[string]]::new()
    $result = Invoke-RunnerSetup @settings -Step {
        param($name)
        $calls.Add($name)
        if ($name -eq $failure) { throw 'launch failed' }
        0
    }
    Assert-Case ($result.code -eq 9 -and $result.stage -eq $failure -and
        $calls.Count -eq [array]::IndexOf($order,$failure)+1) "stop at $failure"
}
foreach ($code in 2,3,4,5,6,7,8,99,$null) {
    $result = Invoke-RunnerSetup @settings -Step { param($name) if ($name -eq 'status') { return $code }; 0 }
    $expected = if ($code -in 2..8) { $code } else { 9 }
    Assert-Case ($result.code -eq $expected -and $result.stage -eq 'status') "status [$code] -> $expected"
}

$build = @{
    Payload=$Payload; Revision=$Revision; Version='0.1.0.0'
    MakeNSIS=$MakeNSIS; OutputDirectory=$OutputDirectory
}
function Assert-Rejected($Overrides, $Message) {
    $inputArgs = $build.Clone()
    foreach ($key in $Overrides.Keys) { $inputArgs[$key] = $Overrides[$key] }
    try { & "$PSScriptRoot\build.ps1" @inputArgs }
    catch {
        if ($_.Exception.Message -notlike "*$Message*") { throw }
        return "PASS rejected $Message"
    }
    throw "Expected rejection $Message"
}
foreach ($version in '1.2.3','0.1.0.65536','0.01.0.0') {
    Assert-Rejected @{Version=$version} 'Invalid four-part'
}
Assert-Rejected @{Revision=('0'*40)} 'Source revision mismatch'
$fixture = (New-Item -ItemType Directory -Path "$OutputDirectory\missing pair").FullName
$Revision | Set-Content -LiteralPath "$fixture\manifest.txt" -Encoding ascii
Assert-Rejected @{Payload=$fixture} 'agentflow-runner.exe'
$fake = "$fixture\agentflow-runner.exe"
'fixture' | Set-Content -LiteralPath $fake -Encoding ascii
Assert-Rejected @{Payload=$fixture} 'Receipt mismatch'
"agentflow-runner.exe $((Get-Item $fake).Length) $((Get-FileHash $fake).Hash)" | Add-Content "$fixture\manifest.txt" -Encoding ascii
Assert-Rejected @{Payload=$fixture} 'Missing DOS header'
& "$PSScriptRoot\build.ps1" @build
Assert-Rejected @{} 'Output already exists'
