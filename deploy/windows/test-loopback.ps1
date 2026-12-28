# A disposable synthetic origin on a Windows-assigned loopback port.
param([Parameter(Mandatory)][string]$OutputDirectory)
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\install.ps1"

function Read-Host($Prompt,[switch]$AsSecureString) {
    if ($AsSecureString) { return ConvertTo-SecureString 'fixture' -AsPlainText -Force }
    if ($Prompt -like 'Login at *') { return 'fixture' }
    return 'YES'
}

$serve = {
    param($listener,$scenario)
    $ErrorActionPreference = 'Stop'
    $authority = $listener.LocalEndpoint.ToString()
    $expected = 'GET /api/auth/current','POST /api/auth/password','GET /api/auth/current',
        'GET /api/auth/current','POST /api/runners/bind-codes'
    $encoding = [Text.Encoding]::ASCII
    for ($i=0; $i -lt $expected.Count; $i++) {
        $pending = $listener.AcceptTcpClientAsync()
        if (!$pending.Wait(5000)) { throw 'missing request' }
        $peer = $pending.Result
        try {
            $peer.ReceiveTimeout = 3000
            $stream = $peer.GetStream()
            $reader = [IO.StreamReader]::new($stream,$encoding)
            if ($reader.ReadLine() -cne ($expected[$i] + ' HTTP/1.1')) { throw 'wrong request' }
            $headers = @{}
            while ($line = $reader.ReadLine()) {
                $key,$value = $line -split ': ',2
                $headers[$key] = $value
            }
            if ($headers.Host -cne $authority -or $headers.Origin -cne "http://$authority") { throw 'origin mismatch' }
            $writer = [IO.StreamWriter]::new($stream,$encoding)
            $writer.NewLine = [Environment]::NewLine
            $writer.AutoFlush = $true
            if ($headers.Expect -eq '100-continue') {
                $writer.WriteLine('HTTP/1.1 100 Continue')
                $writer.WriteLine()
            }
            if ($headers['Content-Length']) {
                $body = [char[]]::new([int]$headers['Content-Length'])
                $null = $reader.ReadBlock($body,0,$body.Length)
                if ($i -eq 1 -and (($body -join '') | ConvertFrom-Json).login -ne 'fixture') { throw 'wrong login' }
            }
            $signedIn = $headers.Cookie -ceq 'fixture=session'
            $status = '200 OK'
            if ($scenario -eq 'denied') { $status = '403 Forbidden' }
            if ($i -ge 2 -and $signedIn -ne ($scenario -eq 'success')) { throw 'session cookie mismatch' }
            $json = '{"user":{"id":0,"loginName":"guest","isGuest":true}}'
            if ($signedIn -or $i -eq 1) { $json = '{"user":{"id":7,"loginName":"fixture","isGuest":false}}' }
            if ($i -eq 4) {
                $json = @{ code='bind-' + ('x' * 22); expiresAt=[DateTimeOffset]::UtcNow.AddMinutes(10).ToString('o') } | ConvertTo-Json -Compress
            }
            $writer.WriteLine("HTTP/1.1 $status")
            if ($i -eq 1) {
                $cookie = 'Set-Cookie: fixture=session; Path=/; HttpOnly; SameSite=Lax'
                if ($scenario -eq 'secure') { $cookie += '; Secure' }
                $writer.WriteLine($cookie)
            }
            $writer.WriteLine('Connection: close')
            $writer.WriteLine('Content-Type: application/json')
            $writer.WriteLine("Content-Length: $($json.Length)")
            $writer.WriteLine()
            $writer.Write($json)
            if ($scenario -eq 'denied' -or ($scenario -eq 'secure' -and $i -eq 2)) { break }
        } finally { $peer.Dispose() }
    }
}

foreach ($scenario in 'success','secure','denied') {
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback,0)
    $server = [PowerShell]::Create()
    try {
        $listener.Start()
        $null = $server.AddScript($serve.ToString()).AddArgument($listener).AddArgument($scenario)
        $job = $server.BeginInvoke()
        $folder = Join-Path $OutputDirectory $scenario
        $settings = @{
            Server='http://' + $listener.LocalEndpoint
            DesktopUserSid='S-1-5-21-100-200-300-1001'
            ProgramFiles64='C:\Program Files'
            ProgramData='C:\Shared Data'
        }
        $result = Invoke-RunnerSetup @settings -Step {
            param($stage,$layout,$argv)
            if ($stage -in 'owner','binding') { return Invoke-LocalSetupStep $stage $layout $argv }
            if ($stage -eq 'protectedFiles') { $layout.Control = (New-Item -ItemType Directory -Path $folder).FullName }
            if ($stage -eq 'start') { return 6 } # stop before any service invocation
            0
        }
        $null = $server.EndInvoke($job)
        if ($server.HadErrors) { throw 'site fixture failed' }
        if ($scenario -eq 'success') {
            $once = Join-Path $folder 'bind.once'
            if ($result.stage -ne 'start' -or $result.code -ne 6 -or (Get-Item $once).Length -ne 27) { throw 'delivery failed' }
            Remove-Item -LiteralPath $once
        } elseif ($result.stage -ne 'owner' -or $result.code -ne 13 -or (Test-Path $folder)) {
            throw 'preflight should stop before changes'
        }
        "PASS loopback $scenario"
    } finally {
        $listener.Stop()
        $server.Dispose()
    }
}
