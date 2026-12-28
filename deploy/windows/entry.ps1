# Invoked only by the elevated x86 NSIS host through native x64 Windows PowerShell.
$ErrorActionPreference = 'Stop'
try {
    . "$PSScriptRoot\install.ps1"
    $rc = Invoke-LocalSetupStep contract $null $null
    if ($rc -ne 0) { exit $rc }
    $server = Read-Host 'Site HTTPS root'
    $name = Read-Host 'Local desktop user name'
    if ([string]::IsNullOrWhiteSpace($name) -or [Management.Automation.WildcardPattern]::ContainsWildcardCharacters($name)) { exit 2 }
    $user = Get-LocalUser -Name $name
    if (!$user.Enabled -or $user.Name -ne $name) { exit 2 }
    if ((Get-LocalGroupMember -SID 'S-1-5-32-544').SID -contains $user.SID) { exit 2 }
    $choice = Read-Host 'Allow explicitly authorized system operations? Type YES to enable [default off]'
    $result = Invoke-RunnerSetup -Server $server -DesktopUserSid $user.SID.Value -SystemOperations:($choice -ceq 'YES') -ProgramFiles64 ([Environment]::GetFolderPath('ProgramFiles')) -ProgramData ([Environment]::GetFolderPath('CommonApplicationData'))
    Write-Host ($result.completed -join ' -> ')
    Write-Host $result.stage $result.reason
    if ($result.code -ne 0) { $null = Read-Host 'Press Enter to close' }
    # Ctrl+C can make powershell.exe return zero. Reserve an explicit completion signal.
    if ($result.code -eq 0) { exit 100 }
    exit $result.code
} catch { exit 14 }
