# Private orchestration for a fresh install. No top-level actions.
. "$PSScriptRoot\provision.ps1"

function Get-RunnerSiteOrigin([string]$Server) {
    # Reject aliases before URI normalization can turn them into loopback.
    if ($Server -cmatch '\Ahttp://127\.0\.0\.1:([1-9][0-9]{0,4})\z' -and [int]$Matches[1] -le 65535) {
        return $Server
    }
    $uri = $null
    if ($Server -match '\Ahttps://[a-z0-9.\-:\[\]]+/?\z' -and
        [uri]::TryCreate($Server,[UriKind]::Absolute,[ref]$uri) -and
        $uri.HostNameType -in 'Dns','IPv4','IPv6' -and $uri.Port -ge 1) {
        return $uri.GetLeftPart([UriPartial]::Authority)
    }
}

function Invoke-RunnerSetup {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)][string]$Server,
        [Parameter(Mandatory)][string]$ProgramFiles64,
        [Parameter(Mandatory)][string]$ProgramData,
        [Parameter(Mandatory)][string]$DesktopUserSid,
        [switch]$SystemOperations,
        [string]$DesktopCodexExe,
        [hashtable]$SiteInteraction,
        [scriptblock]$Step = ${function:Invoke-LocalSetupStep}
    )
    $ErrorActionPreference = 'Stop'
    $messages = @{
        2='Invalid configuration or conflict'
        3='SCM or storage failure'
        4='Binding required'
        5='Heartbeat unconfirmed'
        6='Issuance or registration uncertain. Check the original site record'
        7='Stop unconfirmed'
        8='Background execution not ready'
        9='Background ready. Waiting for desktop sign-in or unlock'
        10='Desktop session conflict'
        11='Desktop launch or pipe readiness unconfirmed'
        12='Desktop permission denied'
        13='Site unavailable, sign-in failed or owner not confirmed'
        14='Step failed or outcome unknown. Inspect before retrying'
        15='Setup requires an elevated administrator token'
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
    # Match desktop.ValidCodexExe without probing the designated user's filesystem.
    if ($PSBoundParameters.ContainsKey('DesktopCodexExe') -and
        $DesktopCodexExe -cnotmatch '\A[A-Za-z]:[\\/][^"\x00\r\n]*(?i:\.exe)\z') { return New-SetupResult 2 }
    $origin = Get-RunnerSiteOrigin $Server
    if (!$origin) { return New-SetupResult 2 }
    foreach ($root in $ProgramFiles64,$ProgramData) {
        if ($root -notmatch '\A[A-Za-z]:\\[^":*?<>|\x00-\x1f/]+\z' -or
            $root -match '[. ](\\|$)') { return New-SetupResult 2 }
    }
    $bin = Join-Path $ProgramFiles64 'TiyLoop\Runner'
    $data = Join-Path $ProgramData 'TiyLoop\Runner'
    if ($bin -eq $data) { return New-SetupResult 2 }
    $layout = @{
        Origin=$origin
        SiteInteraction=$SiteInteraction
        DesktopUserSid=$sid
        Bin=$bin
        Data=$data
        Runner=Join-Path $bin 'agentflow-runner.exe'
        Control=Join-Path $data 'Control'
        Work=Join-Path $data 'Work'
        Runs=Join-Path $data 'Work\runs'
    }
    $install = @('service','install','-server',$layout.Origin,
        '-state',(Join-Path $layout.Control 'state.json'),'-workspace',$layout.Work,'-auto-update=false')
    if ($SystemOperations) { $install += '-system-operations' }
    $install += @('-desktop-user-sid',$DesktopUserSid)
    if ($DesktopCodexExe) { $install += @('-desktop-codex-exe',$DesktopCodexExe) }
    $commands = @{
        install=$install
        start=@('service','start')
        status=@('service','status','-timeout','90s','-require-ready')
    }
    # Only an explicit integer zero advances. Never retry a partial registration.
    try {
        foreach ($stage in 'elevation','inventory','owner','protectedFiles','install','permissions','binding','start','status') {
            try {
                $rc = & $Step $stage $layout $commands[$stage]
            } catch { return New-SetupResult 14 }
            if ($rc -isnot [int]) { return New-SetupResult 14 }
            if ($rc -ne 0) {
                if ($stage -ne 'status' -and $rc -in 8,9) { return New-SetupResult 14 }
                if (!$messages.ContainsKey($rc)) { return New-SetupResult 14 }
                return New-SetupResult $rc
            }
            $completed += $stage
        }
        New-SetupResult 0
    } finally {
        if ($layout.Client) { $layout.Client.Dispose() }
    }
}

function Test-RunnerConflicts($Layout, [string[]]$Services, [string[]]$Tasks) {
    if ($Services -contains 'AgentFlowRunner' -or $Services -contains 'AgentFlowRunnerWorker' -or
        $Tasks -contains 'AgentFlowRunnerDesktop' -or (Test-Path -LiteralPath $Layout.Bin -ErrorAction Stop) -or
        (Test-Path -LiteralPath $Layout.Data -ErrorAction Stop)) { return 2 }
    return 0
}

# Only fixed, validated values enter the Windows command line. Never invoke a shell.
function New-RunnerProcessStartInfo([string]$Executable, [string[]]$Arguments) {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = $Executable
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.Arguments = ($Arguments | ForEach-Object {
        if ($_ -match '["\r\n]|\\$') { throw 'Invalid argument' }
        '"' + $_ + '"'
    }) -join ' '
    return $info
}

function Invoke-RunnerCommand([string]$Runner, [string[]]$Arguments) {
    $process = [Diagnostics.Process]::Start((New-RunnerProcessStartInfo $Runner $Arguments))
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

function Invoke-RunnerAcl {
    $tool = Join-Path ([Environment]::SystemDirectory) 'icacls.exe'
    $info = New-RunnerProcessStartInfo $tool $args
    $info.RedirectStandardOutput = $true
    $process = [Diagnostics.Process]::Start($info)
    try {
        $process.StandardOutput.BaseStream.CopyTo([IO.Stream]::Null)
        $process.WaitForExit()
        if ($process.ExitCode -ne 0) { throw 'Directory permissions failed' }
    } finally { $process.Dispose() }
}

function Grant-RunnerAccess($Layout, $ControlSid, $WorkerSid) {
    # These are fresh, protected directories. Use service SIDs, never LocalService.
    $actors = $ControlSid,$WorkerSid,$Layout.DesktopUserSid
    foreach ($sid in $actors) {
        $prefix = '*' + $sid.Value + ':'
        Invoke-RunnerAcl (Split-Path $Layout.Bin) /grant:r ($prefix + '(X)')
        Invoke-RunnerAcl $Layout.Bin /grant:r ($prefix + '(OI)(CI)RX')
        Invoke-RunnerAcl (Split-Path $Layout.Data) /grant:r ($prefix + '(X)')
        Invoke-RunnerAcl $Layout.Data /grant:r ($prefix + '(X)')
        Invoke-RunnerAcl $Layout.Work /grant:r ($prefix + 'RX')
        # Each executor creates runs\<id>\workspace. Modify descendants only.
        Invoke-RunnerAcl $Layout.Runs /grant:r ($prefix + '(RD,AD,REA,X,RA,RC,S)')
        Invoke-RunnerAcl $Layout.Runs /grant ($prefix + '(OI)(CI)(IO)M')
    }
    # Git checks the data root's attributes when resolving absolute ref paths.
    Invoke-RunnerAcl $Layout.Data /grant ('*' + $Layout.DesktopUserSid.Value + ':(RA)')
    # PowerShell checks the data root's attributes when resolving the worker's workspace.
    Invoke-RunnerAcl $Layout.Data /grant ('*' + $WorkerSid.Value + ':(RA)')
    Invoke-RunnerAcl $Layout.Control /grant:r ('*' + $ControlSid.Value + ':(OI)(CI)M')
    Invoke-RunnerAcl $Layout.Bin /verify /T
    Invoke-RunnerAcl $Layout.Data /verify /T
}

function Test-RunnerElevation {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    try {
        $principal = [Security.Principal.WindowsPrincipal]::new($identity)
        return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    } finally { $identity.Dispose() }
}

# A fresh installation has no saved session. Never consume or replace registration data.
function Get-RunnerBindingStatus($Control, [switch]$LocalDelivery) {
    if (Test-Path -LiteralPath (Join-Path $Control 'bind.pending') -ErrorAction Stop) { return 6 }
    if (Test-Path -LiteralPath (Join-Path $Control 'state.json') -ErrorAction Stop) { return 2 }
    $once = Join-Path $Control 'bind.once'
    if (!(Test-Path -LiteralPath $once -PathType Leaf -ErrorAction Stop)) { return 4 }
    # File metadata cannot identify the confirmed site owner.
    if (!$LocalDelivery) { return 2 }
    $item = Get-Item -LiteralPath $once -Force -ErrorAction Stop
    if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $item.Length -eq 0) { return 2 }
    return 0
}

function Invoke-LocalSetupStep($Stage, $Layout, $Arguments) {
    switch ($Stage) {
        'owner' { return Connect-RunnerSite $Layout }
        'elevation' {
            if (!(Test-RunnerElevation)) { return 15 }
            return 0
        }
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
            $null = New-Item -Path $Layout.Runs -ItemType Directory -ErrorAction Stop
            foreach ($name in 'agentflow-runner.exe','agentflow-gate-mcp.exe','LICENSE',
                'service_go_winio_LICENSE.txt','x-sys-LICENSE.txt','NSIS-LICENSE.txt') {
                [IO.File]::Copy((Join-Path $PSScriptRoot $name),(Join-Path $Layout.Bin $name),$false)
            }
            return 0
        }
        'permissions' {
            $control = [Security.Principal.NTAccount]::new('NT SERVICE\AgentFlowRunner').Translate([Security.Principal.SecurityIdentifier])
            $worker = [Security.Principal.NTAccount]::new('NT SERVICE\AgentFlowRunnerWorker').Translate([Security.Principal.SecurityIdentifier])
            Grant-RunnerAccess $Layout $control $worker
            return 0
        }
        'binding' { return Invoke-RunnerBinding $Layout }
        { $_ -in 'install','start','status' } {
            return Invoke-RunnerCommand $Layout.Runner $Arguments
        }
        default { return 14 }
    }
}
