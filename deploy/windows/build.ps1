# Use a trusted build receipt. Never run either input to identify it.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Payload,
    [Parameter(Mandatory)][string]$Revision,
    [Parameter(Mandatory)][string]$Version,
    [Parameter(Mandatory)][string]$MakeNSIS,
    [Parameter(Mandatory)][string]$OutputDirectory,
    [string]$DefaultSite
)
$ErrorActionPreference = 'Stop'
if ($Version -cnotmatch '\A(?:0|[1-9][0-9]{0,4})(?:\.(?:0|[1-9][0-9]{0,4})){3}\z' -or
    ($Version.Split('.') | Where-Object { [int]$_ -gt 65535 })) { throw 'Invalid four-part file version' }
if ($Revision -cnotmatch '\A[0-9a-f]{40}\z') { throw 'Invalid source revision' }
$Payload = (Get-Item -LiteralPath $Payload).FullName
$MakeNSIS = (Get-Item -LiteralPath $MakeNSIS).FullName
$output = Join-Path (Get-Item -LiteralPath $OutputDirectory).FullName 'TiyLoop-Runner-Setup.exe'
if (Test-Path -LiteralPath $output) { throw 'Output already exists' }
$receipt = @(Get-Content -LiteralPath (Join-Path $Payload 'manifest.txt'))
if ($receipt[0] -cne $Revision) { throw 'Source revision mismatch' }

# The T02 receipt pairs the binaries. Also bind the scripts and licenses to that commit.
function Assert-SetupRevision {
    $head = git -C $PSScriptRoot rev-parse HEAD
    if ($LASTEXITCODE -ne 0 -or $head -cne $Revision) { throw 'Setup revision mismatch' }
    $changes = git -C $PSScriptRoot status --porcelain -- . ../../LICENSE ../../cmd/agentflow-runner/service_go_winio_LICENSE.txt
    if ($LASTEXITCODE -ne 0 -or $changes) { throw 'Uncommitted setup inputs' }
}
Assert-SetupRevision
$defines = @()
$origin = $null
if ($PSBoundParameters.ContainsKey('DefaultSite')) {
    . "$PSScriptRoot\install.ps1"
    $origin = Get-RunnerSiteOrigin $DefaultSite
    if (!$origin -or $origin.Length -gt 320) { throw 'Invalid default site' }
    $defines += "/DDEFAULT_SITE=$origin"
}

function Get-PayloadRecord([string]$Name) {
    $file = Get-Item -LiteralPath (Join-Path $Payload $Name)
    $hash = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash
    $rows = @($receipt -match ('^' + [regex]::Escape($Name) + '\s'))
    if ($rows.Count -ne 1 -or $rows[0] -ne "$Name $($file.Length) $hash") { throw "Receipt mismatch for $Name" }
    $reader = [IO.BinaryReader]::new($file.OpenRead())
    try {
        if ($reader.ReadUInt16() -ne 0x5a4d) { throw "Missing DOS header in $Name" }
        $reader.BaseStream.Position = 60
        $pe = $reader.ReadUInt32()
        $reader.BaseStream.Position = $pe
        if ($reader.ReadUInt32() -ne 0x4550 -or $reader.ReadUInt16() -ne 0x8664) { throw "Expected AMD64 PE in $Name" }
        # Task Scheduler starts this image directly in the user's session.
        # Only the packaged Runner needs IMAGE_SUBSYSTEM_WINDOWS_GUI.
        if ($Name -eq 'agentflow-runner.exe') {
            $optionalHeader = $pe + 24
            $reader.BaseStream.Position = $optionalHeader
            if ($reader.ReadUInt16() -ne 0x20B) { throw "Expected PE32+ in $Name" }
            $reader.BaseStream.Position = $optionalHeader + 68
            if ($reader.ReadUInt16() -ne 2) { throw 'Build the packaged Runner with go build -ldflags=-H=windowsgui' }
        }
    } finally { $reader.Dispose() }
    [ordered]@{ name=$Name; bytes=$file.Length; sha256=$hash }
}

$files = @('agentflow-runner.exe','agentflow-gate-mcp.exe' | ForEach-Object { Get-PayloadRecord $_ })
$compilerVersion = & $MakeNSIS /VERSION
if ($LASTEXITCODE -ne 0 -or "$compilerVersion".Trim() -cne 'v3.13') { throw 'Expected NSIS 3.13' }
foreach ($path in $Payload,$output) {
    if ($path -match '[$"]') { throw 'Unsupported NSIS path' }
}
& $MakeNSIS /NOCONFIG /WX /V3 "/DVERSION=$Version" "/DPAYLOAD=$Payload" "/DOUTPUT=$output" @defines "$PSScriptRoot\setup.nsi" | Out-Host
if ($LASTEXITCODE -ne 0) { throw 'NSIS compile failed' }
Assert-SetupRevision
$package = Get-Item -LiteralPath $output
if ($package.VersionInfo.FileVersion -cne $Version) { throw 'Setup version mismatch' }
foreach ($file in $files) {
    if ((Get-PayloadRecord $file.name).sha256 -ne $file.sha256) { throw 'Input changed during build' }
}
[ordered]@{
    version=$Version; revision=$Revision; inputs=$files; compiler='NSIS 3.13'; defaultSite=$origin
    name=$package.Name; bytes=$package.Length; sha256=(Get-FileHash -LiteralPath $output).Hash
    installable=$true; installationVerified=$false
} | ConvertTo-Json -Depth 4
