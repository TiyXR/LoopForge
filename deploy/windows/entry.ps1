# Invoked only by the elevated x86 NSIS host through native x64 Windows PowerShell.
$ErrorActionPreference = 'Stop'
try {
    # NSIS $CMDLINE starts with the installer name. -File keeps the rest as data.
    if ($args.Count -ne 1 -and ($args.Count -ne 3 -or $args[1] -cne '-desktop-codex-exe')) { exit 2 }
    . "$PSScriptRoot\install.ps1"
    if (!(Test-RunnerElevation)) { exit 15 }
    $server = Read-Host 'Site HTTPS root or http://127.0.0.1:port'
    $name = Read-Host 'Local desktop user name'
    if ([string]::IsNullOrWhiteSpace($name) -or [Management.Automation.WildcardPattern]::ContainsWildcardCharacters($name)) { exit 2 }
    $user = Get-LocalUser -Name $name
    if (!$user.Enabled -or $user.Name -ne $name) { exit 2 }
    # The desktop task uses RunLevel 0. CheckCurrent rejects elevated process tokens.
    $choice = Read-Host 'Allow explicitly authorized system operations? Type YES to enable [default off]'
    $settings = @{
        Server=$server
        DesktopUserSid=$user.SID.Value
        SystemOperations=($choice -ceq 'YES')
        ProgramFiles64=[Environment]::GetFolderPath('ProgramFiles')
        ProgramData=[Environment]::GetFolderPath('CommonApplicationData')
    }
    if ($args.Count -eq 3) { $settings.DesktopCodexExe = $args[2] }
    $result = Invoke-RunnerSetup @settings
    Write-Host ($result.completed -join ' -> ')
    Write-Host $result.stage $result.reason
    if ($result.code -notin 0,9) { $null = Read-Host 'Press Enter to close' }
    # Ctrl+C can make powershell.exe return zero. Reserve an explicit completion signal.
    if ($result.code -eq 0) { exit 100 }
    exit $result.code
} catch { exit 14 }
