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
    DesktopUserSid='S-1-5-21-100-200-300-1001'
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
foreach ($suffix in '0','01','65536','18090/','18090/path','18090?','18090#','-1','+1','xyz','') {
    $bad = $settings.Clone()
    $bad.Server = 'http://127.0.0.1:' + $suffix
    Assert-Case ((Invoke-RunnerSetup @bad -Step { throw 'unexpected' }).code -eq 2) 'reject noncanonical port or suffix'
}
foreach ($url in 'http://127.0.0.1','http://127.0.0.2:18090','http://localhost:18090','http://[::1]:18090',
    'http://2130706433:18090','http://127.1:18090','http://user@127.0.0.1:18090','http://127.0.0.1.example.invalid:18090',
    'http://example.invalid:18090','HTTP://127.0.0.1:18090','ws://127.0.0.1:18090') {
    $bad = $settings.Clone()
    $bad.Server = $url
    Assert-Case ((Invoke-RunnerSetup @bad -Step { throw 'unexpected' }).code -eq 2) 'reject other plaintext origin'
}
foreach ($port in 1,80,18090,19653,65535) {
    $localSettings = $settings.Clone()
    $localSettings.Server = "http://127.0.0.1:$port"
    $observed = @{}
    $result = Invoke-RunnerSetup @localSettings -Step {
        param($stage,$layout,$argv)
        if ($stage -eq 'owner') { $observed.Origin = $layout.Origin }
        if ($stage -eq 'install') { $observed.Server = $argv[3] }
        0
    }
    Assert-Case ($result.code -eq 0 -and $observed.Server -ceq $localSettings.Server -and
        $observed.Origin -ceq $localSettings.Server) "preserve local origin and service argument $port"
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
foreach ($badSid in 'S-1-5-18','S-1-5-19','S-1-5-32-544','user','S-1-5-21-1-2-3-4 -system-operations') {
    $invalid = $settings.Clone()
    $invalid.DesktopUserSid = $badSid
    Assert-Case ((Invoke-RunnerSetup @invalid -Step { throw 'unexpected' }).code -eq 2) 'reject unsuitable SID'
}
foreach ($bad in '','codex.exe','C:codex.exe','1:\codex.exe','\\server\codex.exe',
    'C:\codex.cmd','C:\bad" -system-operations "tool.exe',"C:\bad`ntool.exe") {
    $result = Invoke-RunnerSetup @settings -DesktopCodexExe $bad -Step { throw 'unexpected' }
    Assert-Case ($result.code -eq 2 -and $result.stage -eq 'configuration') 'reject malformed desktop path'
}
$native = Join-Path ([Environment]::SystemDirectory) 'WindowsPowerShell\v1.0\powershell.exe'
foreach ($exitCode in 0,2,5,9,11,12,23) {
    $rc = Invoke-RunnerCommand $native @('-NoProfile','-NonInteractive','-Command',"exit $exitCode")
    Assert-Case ($rc -eq $exitCode) "native exit $exitCode"
}
$failed = Invoke-RunnerSetup @settings -Step {
    param($stage,$layout,$argv)
    if ($stage -eq 'start') {
        $layout.Runner = Join-Path $PSScriptRoot 'absent runner.exe'
        return Invoke-LocalSetupStep $stage $layout $argv
    }
    0
}
Assert-Case ($failed.stage -eq 'start' -and $failed.code -eq 14) 'missing executable does not pass'

& {
    $system = [Environment]::SystemDirectory
    $tool = Microsoft.PowerShell.Management\Join-Path $system 'icacls.exe'
    $path = 'C:\Shared ' + [char]0x4E2D + '\TiyLoop\Runner'
    $permission = '*S-1-5-80-1-2-3-4-5:(OI)(CI)RX'
    $info = New-RunnerProcessStartInfo $tool @($path,'/grant:r',$permission)
    Assert-Case ($info.FileName -ceq $tool -and !$info.UseShellExecute -and $info.CreateNoWindow -and
        $info.Arguments -ceq ('"{0}" "/grant:r" "{1}"' -f $path,$permission)) 'ACL launches without a console and preserves arguments'

    # Substitute a harmless executable at the fixed system-tool lookup.
    function Join-Path($Path,$ChildPath) {
        if ($ChildPath -eq 'icacls.exe') {
            if ($Path -cne $system) { throw 'Unexpected ACL executable directory' }
            return $native
        }
        Microsoft.PowerShell.Management\Join-Path $Path $ChildPath
    }
    $output = @(Invoke-RunnerAcl -NoProfile -NonInteractive -Command 'Write-Output synthetic; exit 0')
    Assert-Case ($output.Count -eq 0) 'ACL zero exit is silent'
    $stages = [Collections.Generic.List[string]]::new()
    $result = Invoke-RunnerSetup @settings -Step {
        param($stage)
        $stages.Add($stage)
        if ($stage -eq 'permissions') {
            Invoke-RunnerAcl -NoProfile -NonInteractive -Command 'exit 23'
        }
        0
    }
    Assert-Case ($result.code -eq 14 -and $result.stage -eq 'permissions' -and
        $stages.Count -eq 6 -and $result.completed -notcontains 'permissions') 'ACL nonzero stops before binding and start'
}


# Intercept only the native calls. Exercise the real preflight and ACL arguments.
& {
    function Test-RunnerElevation { return $elevated }
    foreach ($elevated in $false,$true) {
        $result = Invoke-RunnerSetup @settings -Step {
            param($name)
            if ($name -eq 'elevation') { return Invoke-LocalSetupStep $name $null $null }
            if ($name -eq 'inventory') { return 2 }
            0
        }
        if ($elevated) {
            Assert-Case ($result.stage -eq 'inventory' -and $result.code -eq 2) 'admin reaches inventory'
        } else {
            Assert-Case ($result.stage -eq 'elevation' -and $result.code -eq 15) 'non-admin stops before inventory'
        }
    }
    $grants = [Collections.Generic.List[string]]::new()
    function Invoke-RunnerAcl { $grants.Add($args -join '|') }
    $control = [Security.Principal.SecurityIdentifier]::new('S-1-5-80-1-2-3-4-5')
    $worker = [Security.Principal.SecurityIdentifier]::new('S-1-5-80-6-7-8-9-10')
    $result = Invoke-RunnerSetup @settings -Step {
        param($name,$layout)
        if ($name -eq 'permissions') { Grant-RunnerAccess $layout $control $worker }
        if ($name -eq 'binding') { return 4 }
        0
    }
    Assert-Case ($result.code -eq 4 -and $result.stage -eq 'binding') 'missing binding prevents start'
    $data = 'C:\Shared Data\TiyLoop\Runner'
    $bin = 'C:\Program Files\TiyLoop\Runner'
    foreach ($id in $control.Value,$worker.Value,$settings.DesktopUserSid) {
        $prefix = '*' + $id + ':'
        Assert-Case ($grants.Contains("$bin|/grant:r|$($prefix)(OI)(CI)RX") -and
            $grants.Contains("$data\Work|/grant:r|$($prefix)RX") -and
            $grants.Contains("$data\Work\runs|/grant:r|$($prefix)(RD,AD,REA,X,RA,RC,S)") -and
            $grants.Contains("$data\Work\runs|/grant|$($prefix)(OI)(CI)(IO)M")) "scoped workspace $id"
    }
    $controlAccess = @($grants | Where-Object { $_.StartsWith("$data\Control|") })
    Assert-Case ($controlAccess.Count -eq 1 -and $controlAccess[0] -eq
        "$data\Control|/grant:r|*$($control.Value):(OI)(CI)M") 'controller only for private state'
    $dataAccess = @($grants | Where-Object { $_.StartsWith("$data|/grant") })
    $expectedDataAccess = @(
        "$data|/grant:r|*$($control.Value):(X)"
        "$data|/grant:r|*$($worker.Value):(X)"
        "$data|/grant:r|*$($settings.DesktopUserSid):(X)"
        "$data|/grant|*$($settings.DesktopUserSid):(RA)"
        "$data|/grant|*$($worker.Value):(RA)"
    )
    Assert-Case (($dataAccess -join "`n") -ceq ($expectedDataAccess -join "`n")) 'data root adds only desktop and worker SID read attributes'
    Assert-Case ($grants.Count -eq 26 -and $grants.Contains("$bin|/verify|/T") -and
        $grants.Contains("$data|/verify|/T")) 'only specified rights and verification'
}

& {
    function Test-Path($LiteralPath,$PathType,$ErrorAction) {
        return (Split-Path $LiteralPath -Leaf) -in $files
    }
    function Get-Item($LiteralPath,[switch]$Force,$ErrorAction) {
        [pscustomobject]@{ Length=$length; Attributes=$attributes }
    }
    $folder = 'C:\Synthetic\Control'
    $files = @()
    Assert-Case ((Get-RunnerBindingStatus $folder -LocalDelivery) -eq 4) 'no site handoff'
    $files = @('bind.once')
    $length = 0
    $attributes = [IO.FileAttributes]::Normal
    Assert-Case ((Get-RunnerBindingStatus $folder -LocalDelivery) -eq 2) 'empty handoff'
    $length = 1
    $attributes = [IO.FileAttributes]::ReparsePoint
    Assert-Case ((Get-RunnerBindingStatus $folder -LocalDelivery) -eq 2) 'refuse redirected handoff'
    $attributes = [IO.FileAttributes]::Normal
    Assert-Case ((Get-RunnerBindingStatus $folder) -eq 2) 'direct login rejects other handoff'
    Assert-Case ((Get-RunnerBindingStatus $folder -LocalDelivery) -eq 0) 'complete handoff metadata'
    $files += 'state.json'
    Assert-Case ((Get-RunnerBindingStatus $folder -LocalDelivery) -eq 2) 'pre-existing state prevents fresh binding'
    $files += 'bind.pending'
    Assert-Case ((Get-RunnerBindingStatus $folder -LocalDelivery) -eq 6) 'registration outcome unknown'
}

$codex = 'C:\' + [char]0x5408 + [char]0x6210 + ' & test\Codex CLI\codex.exe'
$order = 'elevation','inventory','owner','protectedFiles','install','permissions','binding','start','status'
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
    $expected += '|-desktop-user-sid|' + $settings.DesktopUserSid
    Assert-Case ($seen.install -ceq $expected -and $seen.runner -ceq 'C:\Program Files\TiyLoop\Runner\agentflow-runner.exe') "install argv system=$enabled"
    Assert-Case ($seen.start -ceq 'service|start' -and $seen.status -ceq 'service|status|-timeout|90s|-require-ready') 'bounded status'
    Assert-Case ($result.code -eq 0 -and $result.stage -eq 'status' -and
        ($result.completed -join ',') -eq ($order -join ',')) 'simulated ready only after all stages'
}
foreach ($enabled in $false,$true) {
    $seen = @{}
    $result = Invoke-RunnerSetup @settings -DesktopCodexExe $codex -SystemOperations:$enabled -Step {
        param($name,$layout,$argv)
        if ($argv) { $seen[$name] = $argv }
        0
    }
    $install = $seen.install
    Assert-Case ($result.code -eq 0 -and $install[-4] -ceq '-desktop-user-sid' -and
        $install[-3] -ceq $settings.DesktopUserSid -and $install[-2] -ceq '-desktop-codex-exe' -and
        $install[-1] -ceq $codex -and ($install -ccontains '-system-operations') -eq $enabled -and
        ($seen.start -join ' ') -ceq 'service start' -and
        ($seen.status -join ' ') -ceq 'service status -timeout 90s -require-ready') "single desktop path system=$enabled"
}
foreach ($failure in $order) {
    $calls = [Collections.Generic.List[string]]::new()
    $result = Invoke-RunnerSetup @settings -Step {
        param($name)
        $calls.Add($name)
        if ($name -eq $failure) { throw 'launch failed' }
        0
    }
    Assert-Case ($result.code -eq 14 -and $result.stage -eq $failure -and
        $calls.Count -eq [array]::IndexOf($order,$failure)+1) "stop at $failure"
}
foreach ($code in 10,11,12) {
    $result = Invoke-RunnerSetup @settings -Step { param($name) if ($name -eq 'start') { return $code }; 0 }
    Assert-Case ($result.stage -eq 'start' -and $result.code -eq $code) "start activation error $code"
}
foreach ($code in 2,3,4,5,6,7,8,9,10,11,12,99,$null) {
    $result = Invoke-RunnerSetup @settings -Step { param($name) if ($name -eq 'status') { return $code }; 0 }
    $expected = if ($code -in 2..12) { $code } else { 14 }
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
('0'*40) | Set-Content -LiteralPath "$fixture\manifest.txt" -Encoding ascii
Assert-Rejected @{Payload=$fixture; Revision=('0'*40)} 'Setup revision mismatch'
$Revision | Set-Content -LiteralPath "$fixture\manifest.txt" -Encoding ascii
Assert-Rejected @{Payload=$fixture} 'agentflow-runner.exe'
$fake = "$fixture\agentflow-runner.exe"
'fixture' | Set-Content -LiteralPath $fake -Encoding ascii
Assert-Rejected @{Payload=$fixture} 'Receipt mismatch'
"agentflow-runner.exe $((Get-Item $fake).Length) $((Get-FileHash $fake).Hash)" | Add-Content "$fixture\manifest.txt" -Encoding ascii
Assert-Rejected @{Payload=$fixture} 'Missing DOS header'
& "$PSScriptRoot\build.ps1" @build
Assert-Rejected @{} 'Output already exists'
