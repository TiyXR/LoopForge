# One short-lived original-site session per installation. No credential persistence.
function New-RunnerSiteClient([string]$Origin) {
    Add-Type -AssemblyName System.Net.Http
    $handler = [Net.Http.HttpClientHandler]::new()
    $handler.AllowAutoRedirect = $false
    $local = $Origin.StartsWith('http://',[StringComparison]::Ordinal)
    if ($local) { $handler.UseProxy = $false }
    $handler.CookieContainer = [Net.CookieContainer]::new()
    $client = [Net.Http.HttpClient]::new($handler)
    $client.BaseAddress = [uri]$Origin
    if ($local) { $client.DefaultRequestHeaders.Host = $Origin.Substring('http://'.Length) }
    $client.Timeout = [TimeSpan]::FromSeconds(25)
    $client.DefaultRequestHeaders.Add('Origin',$Origin)
    return $client
}

function Invoke-RunnerSiteRequest($Client, $Path, $Body) {
    $content = $null
    $response = $null
    try {
        if ($null -eq $Body) {
            $response = $Client.GetAsync($Path).GetAwaiter().GetResult()
        } else {
            $content = [Net.Http.StringContent]::new(($Body | ConvertTo-Json -Compress),[Text.Encoding]::UTF8,'application/json')
            $response = $Client.PostAsync($Path,$content).GetAwaiter().GetResult()
        }
        if ([int]$response.StatusCode -in 401,403) { return $null }
        if ([int]$response.StatusCode -ne 200) { throw 'Unexpected site response' }
        $reply = $response.Content.ReadAsStringAsync().GetAwaiter().GetResult() | ConvertFrom-Json -ErrorAction Stop
        if ($null -eq $reply) { throw 'Missing site response' }
        return $reply
    } finally {
        if ($response) { $response.Dispose() }
        if ($content) { $content.Dispose() }
    }
}

function Get-RunnerOwner($Reply) {
    $user = $Reply.user
    if ($Reply.accountDisabled -or $user.isGuest -isnot [bool] -or $user.isGuest -or
        ($user.id -isnot [int] -and $user.id -isnot [long]) -or $user.id -le 0 -or
        $user.loginName -isnot [string] -or
        [string]::IsNullOrWhiteSpace($user.loginName)) { throw 'Site owner unavailable' }
    return $user
}

function Connect-RunnerSite($Layout) {
    try {
        $client = New-RunnerSiteClient $Layout.Origin
        $Layout.Client = $client
        $current = Invoke-RunnerSiteRequest $client '/api/auth/current'
        if ($current.accountDisabled) { return 13 }
        if ($current.user.isGuest -is [bool] -and $current.user.isGuest) {
            $login = Read-Host "Login at $($Layout.Origin) (leave blank for prearranged local delivery)"
            if ([string]::IsNullOrWhiteSpace($login)) {
                if ((Read-Host 'Type LOCAL to wait for the authorized site process on this machine') -cne 'LOCAL') { return 13 }
                $Layout.LocalDelivery = $true
                return 0
            }
            $password = Read-Host 'Site password' -AsSecureString
            try {
                $loginReply = Invoke-RunnerSiteRequest $client '/api/auth/password' @{
                    login=$login
                    password=[Net.NetworkCredential]::new('', $password).Password
                }
            } finally { $password.Dispose() }
            $signedIn = Get-RunnerOwner $loginReply
            $current = Invoke-RunnerSiteRequest $client '/api/auth/current'
            if ($current.user.id -ne $signedIn.id -or $current.user.loginName -cne $signedIn.loginName) { return 13 }
        }
        $owner = Get-RunnerOwner $current
        if ((Read-Host "Register at $($Layout.Origin) for $($owner.loginName)? Type YES to confirm") -cne 'YES') { return 13 }
        $Layout.OwnerId = $owner.id
        return 0
    } catch { return 13 }
}

function Publish-RunnerBinding($Control, [string]$Code) {
    $temp = Join-Path $Control ([IO.Path]::GetRandomFileName())
    $stream = [IO.File]::Open($temp,'CreateNew','Write','None')
    try {
        try {
            $bytes = [Text.Encoding]::UTF8.GetBytes($Code)
            $stream.Write($bytes,0,$bytes.Length)
        } finally { $stream.Dispose() }
        $status = Get-RunnerBindingStatus $Control
        if ($status -ne 4) { return $status }
        [IO.File]::Move($temp,(Join-Path $Control 'bind.once'))
        $temp = $null
        return 0
    } finally {
        if ($temp) { [IO.File]::Delete($temp) }
    }
}

function Invoke-RunnerBinding($Layout) {
    $status = Get-RunnerBindingStatus $Layout.Control -LocalDelivery:([bool]$Layout.LocalDelivery)
    if ($status -ne 4) { return $status }
    if ($Layout.LocalDelivery) {
        Write-Host "Waiting for local site delivery in $($Layout.Control)"
        $timer = [Diagnostics.Stopwatch]::StartNew()
        while ($timer.Elapsed.TotalSeconds -lt 90) {
            Start-Sleep -Milliseconds 500
            $status = Get-RunnerBindingStatus $Layout.Control -LocalDelivery
            if ($status -ne 4) { return $status }
        }
        return 4
    }
    if (!$Layout.OwnerId) { return 13 }
    try {
        $owner = Get-RunnerOwner (Invoke-RunnerSiteRequest $Layout.Client '/api/auth/current')
        if ($owner.id -ne $Layout.OwnerId) { return 13 }
    } catch { return 13 }
    # Local delivery may have arrived during the owner check.
    $status = Get-RunnerBindingStatus $Layout.Control
    if ($status -ne 4) { return $status }
    # A lost response may mean the site already issued a code. Never resubmit.
    try {
        $reply = Invoke-RunnerSiteRequest $Layout.Client '/api/runners/bind-codes' @{}
        if ($null -eq $reply) { return 4 }
        if ($reply.code -isnot [string] -or $reply.code -cnotmatch '\Abind-[A-Za-z0-9_-]{22}\z' -or
            [DateTimeOffset]$reply.expiresAt -le [DateTimeOffset]::UtcNow) { return 6 }
    } catch { return 6 }
    try { return Publish-RunnerBinding $Layout.Control $reply.code }
    catch { return 3 }
}
