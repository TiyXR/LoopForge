# Exercise the production request builder and handoff with an in-memory site.
[CmdletBinding()]
param([Parameter(Mandatory)][string]$OutputDirectory)

$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\install.ps1"
function Assert-Provision($Ok, $Case) {
    if (!$Ok) { throw "FAIL $Case" }
    "PASS $Case"
}

$client = New-RunnerSiteClient 'https://example.invalid:8443'
try {
    Assert-Provision ($client.BaseAddress.AbsoluteUri -ceq 'https://example.invalid:8443/' -and
        ($client.DefaultRequestHeaders.GetValues('Origin') -join '') -ceq 'https://example.invalid:8443') 'same-origin headers'
} finally { $client.Dispose() }

function New-StubReply($Body, $Status=200) {
    $response = [Net.Http.HttpResponseMessage]::new([Net.HttpStatusCode]$Status)
    $response.Content = [Net.Http.StringContent]::new(($Body | ConvertTo-Json -Compress))
    $pending = [Threading.Tasks.TaskCompletionSource[Net.Http.HttpResponseMessage]]::new()
    $pending.SetResult($response)
    $pending.Task
}

function New-RunnerSiteClient($Origin) {
    if ($Origin -cne $expectedOrigin) { throw 'wrong origin' }
    $site = [pscustomobject]@{ Calls=[Collections.Generic.List[string]]::new(); Closed=$false }
    $trace.Site = $site
    $site | Add-Member ScriptMethod Dispose { $this.Closed=$true }
    $site | Add-Member ScriptMethod GetAsync {
        param($path)
        $this.Calls.Add($path)
        if ($path -cne '/api/auth/current') { throw 'unexpected query' }
        if ($scenario -eq 'redirect') { return New-StubReply @{} 302 }
        if ($scenario -eq 'recheck' -and $this.Calls.Count -eq 2) { [IO.File]::WriteAllText($once,'existing') }
        if ($scenario -in 'login','pre-login','denied','external','late-external','no-cookie',
            'gui-login','gui-cancel-login','gui-cancel-confirmation','gui-local' -and
            ($this.Calls.Count -eq 1 -or $scenario -eq 'no-cookie')) {
            return New-StubReply @{user=@{id=0;loginName='guest';isGuest=$true}}
        }
        $id = if ($scenario -eq 'changed' -and $this.Calls.Count -gt 1) { 8 } else { 7 }
        New-StubReply @{user=@{id=$id;loginName='fixture';isGuest=$false}}
    }
    $site | Add-Member ScriptMethod PostAsync {
        param($path,$content)
        $this.Calls.Add($path)
        $body = $content.ReadAsStringAsync().Result | ConvertFrom-Json
        if ($path -ceq '/api/auth/password') {
            if ($body.login -cne 'fixture' -or $body.password -cne 'synthetic-only') { throw 'wrong body' }
            if ($scenario -eq 'denied') { return New-StubReply @{} 401 }
            return New-StubReply @{user=@{id=7;loginName='fixture';isGuest=$false}}
        }
        if ($path -cne '/api/runners/bind-codes') { throw 'unexpected post' }
        if ($scenario -eq 'lost') { throw 'no reply' }
        if ($scenario -eq 'refused') { return New-StubReply @{} 403 }
        if ($scenario -eq 'collision') { [IO.File]::WriteAllText($once,'existing') }
        $age = if ($scenario -eq 'expired') { -1 } else { 10 }
        New-StubReply @{code=$synthetic;expiresAt=[DateTimeOffset]::UtcNow.AddMinutes($age).ToString('o')}
    }
    return $site
}

function Read-Host($Prompt,[switch]$AsSecureString) {
    if ($AsSecureString) { return [Net.NetworkCredential]::new('', 'synthetic-only').SecurePassword }
    if ($Prompt -like 'Login at *') {
        if ($scenario -in 'external','late-external') { return '' }
        return 'fixture'
    }
    if ($Prompt -like 'Type LOCAL*') { return 'LOCAL' }
    if ($scenario -eq 'cancel') { return 'NO' }
    return 'YES'
}

function Start-Sleep([int]$Milliseconds) {
    if ($scenario -ne 'late-external' -or $trace.Waited) { throw 'unexpected wait' }
    $trace.Waited = $true
    [IO.File]::WriteAllText($once,'existing')
}

$synthetic = 'bind-' + ('x' * 22)
$expectedOrigin = 'https://example.invalid:8443'
$settings = @{
    DesktopUserSid='S-1-5-21-100-200-300-1001'
    ProgramFiles64='C:\Program Files'
    ProgramData='C:\Shared Data'
    Server=$expectedOrigin
}
$cases = [ordered]@{
    login=0; active=0; external=0; 'late-external'=0
    'pre-login'=2; 'pre-active'=2; recheck=2; denied=13; cancel=13; redirect=13
    'no-cookie'=13; changed=13; lost=6; expired=6; refused=4; collision=2; pending=6; unknown=6
    'gui-login'=0; 'gui-cancel-login'=13; 'gui-cancel-confirmation'=13; 'gui-local'=0
}
foreach ($scenario in $cases.Keys) {
    $trace = @{}
    $control = Join-Path $OutputDirectory $scenario
    $once = Join-Path $control 'bind.once'
    $interaction = if ($scenario -like 'gui-*') {
        @{
            SignIn={
                param($origin)
                if ($origin -cne $expectedOrigin) { throw 'Wrong GUI origin' }
                if ($scenario -eq 'gui-cancel-login') { return }
                if ($scenario -eq 'gui-local') { return @{LocalDelivery=$true} }
                return @{Login='fixture'; Password=[Net.NetworkCredential]::new('', 'synthetic-only').SecurePassword}
            }
            ConfirmOwner={
                param($origin,$login)
                if ($origin -cne $expectedOrigin -or $login -cne 'fixture') { throw 'Wrong confirmed identity' }
                return $scenario -ne 'gui-cancel-confirmation'
            }
        }
    }
    $result = Invoke-RunnerSetup @settings -SiteInteraction $interaction -Step {
        param($stage,$layout,$argv)
        switch ($stage) {
            'owner' { return Invoke-LocalSetupStep $stage $layout $argv }
            'protectedFiles' {
                $layout.Control = (New-Item -ItemType Directory -Path $control -ErrorAction Stop).FullName
            }
            'binding' {
                if ($scenario -in 'external','pre-login','pre-active','gui-local') { [IO.File]::WriteAllText($once,'existing') }
                if ($scenario -eq 'pending') { [IO.File]::WriteAllBytes((Join-Path $control 'bind.pending'),@()) }
                return Invoke-LocalSetupStep $stage $layout $argv
            }
            'start' {
                $trace.Started=$true
                if ($scenario -eq 'unknown') { return 6 }
            }
        }
        0
    }
    $calls = $trace.Site.Calls
    $issues = @($calls -ceq '/api/runners/bind-codes').Count
    $logins = @($calls -ceq '/api/auth/password').Count
    $issueExpected = $scenario -in 'login','active','lost','expired','refused','collision','unknown','gui-login'
    $loginExpected = $scenario -in 'login','pre-login','denied','no-cookie','gui-login','gui-cancel-confirmation'
    if ($scenario -in 'pre-login','pre-active','recheck') {
        Assert-Provision ($result.stage -eq 'binding' -and $result.code -eq 2 -and !$issues -and !$trace.Started) `
            "$scenario stage=$($result.stage) code=$($result.code) issues=$issues started=$([bool]$trace.Started)"
    }
    Assert-Provision ($result.code -eq $cases[$scenario] -and $trace.Site.Closed -and
        $issues -eq [int]$issueExpected -and $logins -eq [int]$loginExpected -and
        [bool]$trace.Started -eq ($scenario -in 'login','active','external','late-external','unknown','gui-login','gui-local')) `
        "$scenario stage=$($result.stage) code=$($result.code) logins=$logins issues=$issues closed=$($trace.Site.Closed) started=$([bool]$trace.Started)"
    if ($result.stage -eq 'owner') {
        Assert-Provision (!(Test-Path -LiteralPath $control)) "$scenario stopped before files"
    } else {
        $expected = switch ($scenario) {
            { $_ -in 'active','login','unknown','gui-login' } { $synthetic }
            { $_ -in 'external','late-external','pre-login','pre-active','recheck','collision','gui-local' } { 'existing' }
        }
        if ($expected) {
            Assert-Provision ([Text.Encoding]::UTF8.GetString([IO.File]::ReadAllBytes($once)) -ceq $expected) "$scenario file contents"
            Remove-Item -LiteralPath $once
        }
        if ($scenario -eq 'pending') { Remove-Item -LiteralPath (Join-Path $control 'bind.pending') }
        Assert-Provision (@(Get-ChildItem -Force -LiteralPath $control).Count -eq 0) "$scenario no staging residue"
    }
}
