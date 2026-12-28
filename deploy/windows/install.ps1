# Private orchestration for a fresh install. No top-level actions.
function Invoke-RunnerSetup {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)][string]$Server,
        [Parameter(Mandatory)][string]$ProgramFiles64,
        [Parameter(Mandatory)][string]$ProgramData,
        [switch]$SystemOperations,
        [scriptblock]$Step = ${function:Invoke-LocalSetupStep}
    )
    $ErrorActionPreference = 'Stop'
    $messages = @{
        2='Invalid configuration or conflict'
        3='SCM or storage failure'
        4='Binding required'
        5='Heartbeat unconfirmed'
        6='Registration uncertain. Check platform before retrying'
        7='Stop unconfirmed'
        8='Execution and desktop integration incomplete'
        9='Step could not run or returned an unknown result'
    }
    $completed = @()
    function Stop-Setup([int]$Code) {
        [pscustomobject]@{ stage=$stage; code=$Code; reason=$messages[$Code]; completed=$completed }
    }
    $stage = 'configuration'
    $uri = $null
    if ($Server -notmatch '\Ahttps://[a-z0-9.\-:\[\]]+/?\z' -or
        ![uri]::TryCreate($Server,[UriKind]::Absolute,[ref]$uri) -or
        $uri.HostNameType -notin 'Dns','IPv4','IPv6' -or $uri.Port -lt 1) { return Stop-Setup 2 }
    foreach ($root in $ProgramFiles64,$ProgramData) {
        if ($root -notmatch '\A[A-Za-z]:\\[^":*?<>|\x00-\x1f/]+\z' -or
            $root -match '[. ](\\|$)') { return Stop-Setup 2 }
    }
    $bin = Join-Path $ProgramFiles64 'TiyLoop\Runner'
    $data = Join-Path $ProgramData 'TiyLoop\Runner'
    if ($bin -eq $data) { return Stop-Setup 2 }
    $layout = @{
        Bin=$bin
        Data=$data
        Runner=Join-Path $bin 'agentflow-runner.exe'
        Control=Join-Path $data 'Control'
        Work=Join-Path $data 'Work'
    }
    $install = @('service','install','-server',$uri.GetLeftPart([UriPartial]::Authority),
        '-state',(Join-Path $layout.Control 'state.json'),'-workspace',$layout.Work,'-auto-update=false')
    if ($SystemOperations) { $install += '-system-operations' }
    $commands = @{
        install=$install
        start=@('service','start')
        status=@('service','status','-timeout','90s')
    }
    # Only an explicit integer zero advances. Never retry a partial registration.
    foreach ($stage in 'inventory','contract','protectedFiles','install','permissions','binding','start','status') {
        try {
            $rc = & $Step $stage $layout $commands[$stage]
        } catch { return Stop-Setup 9 }
        if ($rc -isnot [int]) { return Stop-Setup 9 }
        if ($rc -ne 0) {
            if (!$messages.ContainsKey($rc)) { return Stop-Setup 9 }
            return Stop-Setup $rc
        }
        $completed += $stage
    }
    # status 0 confirms heartbeat only. Require a separate readiness contract.
    $stage = 'readiness'
    Stop-Setup 8
}

function Test-RunnerConflicts($Layout, [string[]]$Services, [string[]]$Tasks) {
    if ($Services -contains 'AgentFlowRunner' -or $Services -contains 'AgentFlowRunnerWorker' -or
        $Tasks -contains 'AgentFlowRunnerDesktop' -or (Test-Path -LiteralPath $Layout.Bin -ErrorAction Stop) -or
        (Test-Path -LiteralPath $Layout.Data -ErrorAction Stop)) { return 2 }
    return 0
}

function Invoke-LocalSetupStep($Stage, $Layout, $Arguments) {
    switch ($Stage) {
        'inventory' {
            $services = (Get-Service -ErrorAction Stop).Name
            $tasks = (Get-ScheduledTask -TaskPath '\' -ErrorAction Stop).TaskName
            return Test-RunnerConflicts $Layout $services $tasks
        }
        'contract' { return 8 }
        { $_ -in 'install','start','status' } {
            # Array splatting keeps paths with spaces in one argument. Do not log CLI output.
            $PSNativeCommandUseErrorActionPreference = $false
            & $Layout.Runner @Arguments *> $null
            return $LASTEXITCODE
        }
        default { return 8 }
    }
}
