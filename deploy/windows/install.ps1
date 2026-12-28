# Private orchestration for a fresh install. No top-level actions.
function Invoke-RunnerSetup {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)][string]$Server,
        [Parameter(Mandatory)][string]$ProgramFiles64,
        [Parameter(Mandatory)][string]$ProgramData,
        [Parameter(Mandatory)][string]$DesktopUserSid,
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
        8='Background execution not ready'
        9='Background ready. Waiting for desktop sign-in or unlock'
        10='Desktop session conflict'
        11='Desktop launch or pipe readiness unconfirmed'
        12='Desktop permission denied'
        13='Runner lacks desktop installation or required readiness support'
        14='Step failed or outcome unknown. Inspect before retrying'
        0='Runner and desktop ready'
    }
    $completed = @()
    function New-SetupResult([int]$Code) {
        [pscustomobject]@{ stage=$stage; code=$Code; reason=$messages[$Code]; completed=$completed }
    }
    $stage = 'configuration'
    if ($DesktopUserSid -cnotmatch '\AS-1-5-21-(?:[0-9]{1,10}-){3}[0-9]{1,10}\z') { return New-SetupResult 2 }
    try { $sid = [Security.Principal.SecurityIdentifier]::new($DesktopUserSid) } catch { return New-SetupResult 2 }
    if ($sid.Value -cne $DesktopUserSid) { return New-SetupResult 2 }
    $uri = $null
    if ($Server -notmatch '\Ahttps://[a-z0-9.\-:\[\]]+/?\z' -or
        ![uri]::TryCreate($Server,[UriKind]::Absolute,[ref]$uri) -or
        $uri.HostNameType -notin 'Dns','IPv4','IPv6' -or $uri.Port -lt 1) { return New-SetupResult 2 }
    foreach ($root in $ProgramFiles64,$ProgramData) {
        if ($root -notmatch '\A[A-Za-z]:\\[^":*?<>|\x00-\x1f/]+\z' -or
            $root -match '[. ](\\|$)') { return New-SetupResult 2 }
    }
    $bin = Join-Path $ProgramFiles64 'TiyLoop\Runner'
    $data = Join-Path $ProgramData 'TiyLoop\Runner'
    if ($bin -eq $data) { return New-SetupResult 2 }
    $layout = @{
        DesktopUserSid=$sid
        Bin=$bin
        Data=$data
        Runner=Join-Path $bin 'agentflow-runner.exe'
        Control=Join-Path $data 'Control'
        Work=Join-Path $data 'Work'
    }
    $install = @('service','install','-server',$uri.GetLeftPart([UriPartial]::Authority),
        '-state',(Join-Path $layout.Control 'state.json'),'-workspace',$layout.Work,'-auto-update=false')
    if ($SystemOperations) { $install += '-system-operations' }
    $install += @('-desktop-user-sid',$DesktopUserSid)
    $commands = @{
        install=$install
        start=@('service','start')
        status=@('service','status','-timeout','90s','-require-ready')
    }
    # Only an explicit integer zero advances. Never retry a partial registration.
    foreach ($stage in 'contract','inventory','protectedFiles','install','permissions','binding','start','status') {
        try {
            $rc = & $Step $stage $layout $commands[$stage]
        } catch { return New-SetupResult 14 }
        if ($rc -isnot [int]) { return New-SetupResult 14 }
        if ($rc -ne 0) {
            if ($stage -ne 'status' -and $rc -in 8,9,10,11) { return New-SetupResult 14 }
            if (!$messages.ContainsKey($rc)) { return New-SetupResult 14 }
            return New-SetupResult $rc
        }
        $completed += $stage
    }
    New-SetupResult 0
}

function Test-RunnerConflicts($Layout, [string[]]$Services, [string[]]$Tasks) {
    if ($Services -contains 'AgentFlowRunner' -or $Services -contains 'AgentFlowRunnerWorker' -or
        $Tasks -contains 'AgentFlowRunnerDesktop' -or (Test-Path -LiteralPath $Layout.Bin -ErrorAction Stop) -or
        (Test-Path -LiteralPath $Layout.Data -ErrorAction Stop)) { return 2 }
    return 0
}

# Only fixed, validated values enter the Windows command line. Never invoke a shell.
function Invoke-RunnerCommand([string]$Runner, [string[]]$Arguments) {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = $Runner
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.Arguments = ($Arguments | ForEach-Object {
        if ($_ -match '["\r\n]|\\$') { throw 'Invalid argument' }
        '"' + $_ + '"'
    }) -join ' '
    $process = [Diagnostics.Process]::Start($info)
    try {
        if (!$process.WaitForExit(100000)) { return 14 }
        return $process.ExitCode
    } finally { $process.Dispose() }
}

# Windows PowerShell 5.1 creates the directory with a protected DACL in one call.
# Publish a fresh parent by rename. Never adopt or re-ACL an existing TiyLoop tree.
function New-RunnerRoot($Path) {
    $parent = Split-Path $Path
    $temp = Join-Path (Split-Path $parent) ([IO.Path]::GetRandomFileName())
    $acl = [Security.AccessControl.DirectorySecurity]::new()
    $acl.SetAccessRuleProtection($true,$false)
    foreach ($id in 'S-1-5-18','S-1-5-32-544') {
        $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new(
            [Security.Principal.SecurityIdentifier]::new($id),'FullControl',
            'ContainerInherit,ObjectInherit','None','Allow'))
    }
    $null = [IO.Directory]::CreateDirectory($temp,$acl)
    [IO.Directory]::Move($temp,$parent)
    $null = New-Item -Path $Path -ItemType Directory -ErrorAction Stop
}

function Grant-RunnerAccess($Path, $Sid, $Rights) {
    $tool = Join-Path ([Environment]::SystemDirectory) 'icacls.exe'
    & $tool $Path /grant:r ("*" + $Sid.Value + ':(OI)(CI)' + $Rights) | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Access grant failed' }
    & $tool $Path /verify /T | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'ACL verification failed' }
}

function Invoke-LocalSetupStep($Stage, $Layout, $Arguments) {
    switch ($Stage) {
        # Remove only after the bundled Runner implements both frozen switches.
        'contract' { return 13 }
        'inventory' {
            $services = (Get-Service -ErrorAction Stop).Name
            $tasks = (Get-ScheduledTask -TaskPath '\' -ErrorAction Stop).TaskName
            foreach ($path in $Layout.Bin,$Layout.Data) {
                if (Test-Path -LiteralPath (Split-Path $path) -ErrorAction Stop) { return 2 }
            }
            return Test-RunnerConflicts $Layout $services $tasks
        }
        'protectedFiles' {
            New-RunnerRoot $Layout.Bin
            New-RunnerRoot $Layout.Data
            $null = New-Item -Path $Layout.Control,$Layout.Work -ItemType Directory -ErrorAction Stop
            foreach ($name in 'agentflow-runner.exe','agentflow-gate-mcp.exe','LICENSE',
                'service_go_winio_LICENSE.txt','x-sys-LICENSE.txt','NSIS-LICENSE.txt') {
                [IO.File]::Copy((Join-Path $PSScriptRoot $name),(Join-Path $Layout.Bin $name),$false)
            }
            return 0
        }
        'permissions' {
            $control = [Security.Principal.NTAccount]::new('NT SERVICE\AgentFlowRunner').Translate([Security.Principal.SecurityIdentifier])
            $worker = [Security.Principal.NTAccount]::new('NT SERVICE\AgentFlowRunnerWorker').Translate([Security.Principal.SecurityIdentifier])
            foreach ($sid in $control,$worker,$Layout.DesktopUserSid) {
                Grant-RunnerAccess $Layout.Bin $sid RX
            }
            Grant-RunnerAccess $Layout.Control $control M
            Grant-RunnerAccess $Layout.Work $worker M
            return 0
        }
        'binding' {
            # The site supplies the file directly inside the protected folder.
            $once = Join-Path $Layout.Control 'bind.once'
            Write-Host "Waiting up to 90 seconds for site provisioning at $once"
            $timer = [Diagnostics.Stopwatch]::StartNew()
            while ($timer.Elapsed.TotalSeconds -lt 90) {
                if (Test-Path -LiteralPath $once -PathType Leaf) {
                    $item = Get-Item -LiteralPath $once -Force
                    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) { return 4 }
                    if ($item.Length -gt 0) { return 0 }
                }
                Start-Sleep -Milliseconds 500
            }
            return 4
        }
        { $_ -in 'install','start','status' } {
            return Invoke-RunnerCommand $Layout.Runner $Arguments
        }
        default { return 14 }
    }
}
