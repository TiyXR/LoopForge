# Invoked by the elevated NSIS host in native x64 Windows PowerShell.
$ErrorActionPreference = 'Stop'
try {
    # The two settings from the installer page precede the original NSIS
    # command line, which starts with the installer name.
    if ($args.Count -notin 3,5 -or $args[1] -cnotin '0','1' -or
        ($args.Count -eq 5 -and ($args[3] -cne '-desktop-codex-exe' -or
            [string]::IsNullOrWhiteSpace($args[4])))) { exit 2 }
    . "$PSScriptRoot\install.ps1"
    if (!(Test-RunnerElevation)) { exit 15 }
    Add-Type -AssemblyName System.Windows.Forms,System.Drawing
    . "$PSScriptRoot\ui.ps1"
    $codexExe = if ($args.Count -eq 5) { $args[4] }
    exit (Invoke-RunnerGraphicalSetup $args[0] ($args[1] -ceq '1') $codexExe)
} catch { exit 14 }
