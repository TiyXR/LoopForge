# WinForms presentation for the packaged setup. Importing this script has no side effects.
function Get-RunnerInteractiveLocalName {
    $session = [Diagnostics.Process]::GetCurrentProcess().SessionId
    if ($session -le 0) { return }
    try {
        if (!('TiyLoop.Setup.Session' -as [type])) {
            Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;

namespace TiyLoop.Setup {
    public static class Session {
        [DllImport("wtsapi32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
        private static extern bool WTSQuerySessionInformation(
            IntPtr server, int session, int field, out IntPtr buffer, out int bytes);

        [DllImport("wtsapi32.dll")]
        private static extern void WTSFreeMemory(IntPtr buffer);

        private static string ReadName(int session, int field) {
            IntPtr buffer;
            int bytes;
            if (!WTSQuerySessionInformation(IntPtr.Zero, session, field, out buffer, out bytes))
                return null;
            try { return bytes >= 2 ? Marshal.PtrToStringUni(buffer) : null; }
            finally { WTSFreeMemory(buffer); }
        }

        public static string LocalName(int session) {
            IntPtr buffer;
            int bytes;
            // WTSConnectState (8), WTSActive (0).
            if (!WTSQuerySessionInformation(IntPtr.Zero, session, 8, out buffer, out bytes))
                return null;
            try {
                if (bytes != 4 || Marshal.ReadInt32(buffer) != 0) return null;
            } finally { WTSFreeMemory(buffer); }
            // WTSUserName (5) and WTSDomainName (7) refer to the desktop session,
            // even when the installer was elevated using another administrator.
            return String.Equals(ReadName(session, 7), Environment.MachineName,
                StringComparison.OrdinalIgnoreCase) ? ReadName(session, 5) : null;
        }
    }
}
'@
        }
        return [TiyLoop.Setup.Session]::LocalName($session)
    } catch { return }
}

function New-RunnerForm([string]$Title, [int]$Height) {
    $form = [Windows.Forms.Form]::new()
    $form.Text = $Title
    $form.StartPosition = 'CenterScreen'
    $form.FormBorderStyle = 'FixedDialog'
    $form.MaximizeBox = $false
    $form.MinimizeBox = $false
    $form.AutoScaleMode = 'Font'
    $form.ClientSize = [Drawing.Size]::new(500, $Height)
    return $form
}

function Add-RunnerControl($Form, $Control, [int]$X, [int]$Y, [int]$Width, [int]$Height, [string]$Text) {
    $Control.SetBounds($X,$Y,$Width,$Height)
    $Control.Text = $Text
    $Form.Controls.Add($Control)
    return $Control
}

function Add-RunnerDialogButtons($Form, [string]$Label, [int]$Y) {
    $ok = Add-RunnerControl $Form ([Windows.Forms.Button]::new()) 280 $Y 100 28 $Label
    $cancel = Add-RunnerControl $Form ([Windows.Forms.Button]::new()) 386 $Y 96 28 'Cancel'
    $ok.DialogResult = 'OK'
    $cancel.DialogResult = 'Cancel'
    $Form.AcceptButton = $ok
    $Form.CancelButton = $cancel
    return $ok
}

function Select-RunnerDesktopUser([string]$Origin) {
    $accounts = @(Get-LocalUser | Where-Object {
        $_.Enabled -and $_.SID.Value -match '\AS-1-5-21-(?:[0-9]{1,10}-){3}[0-9]{1,10}\z'
    } | Sort-Object Name)
    if (!$accounts.Count) { return }
    $form = New-RunnerForm 'TiyLoop Runner - Desktop account' 152
    try {
        $site = Add-RunnerControl $form ([Windows.Forms.TextBox]::new()) 16 16 466 24 $Origin
        $site.ReadOnly = $true
        $null = Add-RunnerControl $form ([Windows.Forms.Label]::new()) 16 48 466 18 'Confirm the local Windows account for the desktop helper.'
        $list = Add-RunnerControl $form ([Windows.Forms.ComboBox]::new()) 16 72 466 24 ''
        $list.DropDownStyle = 'DropDownList'
        $list.DisplayMember = 'Name'
        $preferred = Get-RunnerInteractiveLocalName
        foreach ($account in $accounts) {
            $index = $list.Items.Add($account)
            if ($preferred -and $account.Name -ieq $preferred) { $list.SelectedIndex = $index }
        }
        $ok = Add-RunnerDialogButtons $form 'Continue' 112
        $ok.Enabled = $list.SelectedIndex -ge 0
        $list.Add_SelectedIndexChanged({ $ok.Enabled = $list.SelectedIndex -ge 0 }.GetNewClosure())
        if ($form.ShowDialog() -ne 'OK') { return }
        # Revalidate the selected identity before using its SID.
        $selected = Get-LocalUser -SID $list.SelectedItem.SID
        if ($selected.Enabled -and $selected.SID.Value -ceq $list.SelectedItem.SID.Value) { return $selected }
    } finally { $form.Dispose() }
}

function Show-RunnerSiteSignIn([string]$Origin, $Owner) {
    $form = New-RunnerForm 'TiyLoop Runner - Site sign-in' 208
    $password = $null
    try {
        $site = Add-RunnerControl $form ([Windows.Forms.TextBox]::new()) 16 16 466 24 $Origin
        $site.ReadOnly = $true
        $null = Add-RunnerControl $form ([Windows.Forms.Label]::new()) 16 54 466 18 'Site username'
        $login = Add-RunnerControl $form ([Windows.Forms.TextBox]::new()) 16 74 466 24 ''
        $null = Add-RunnerControl $form ([Windows.Forms.Label]::new()) 16 108 466 18 'Site password'
        $password = Add-RunnerControl $form ([Windows.Forms.TextBox]::new()) 16 128 466 24 ''
        $password.UseSystemPasswordChar = $true
        $ok = Add-RunnerDialogButtons $form 'Sign in' 166
        $ok.Enabled = $false
        $login.Add_TextChanged({
            $ok.Enabled = ![string]::IsNullOrWhiteSpace($login.Text) -and $password.TextLength -gt 0
        }.GetNewClosure())
        $password.Add_TextChanged({
            $ok.Enabled = ![string]::IsNullOrWhiteSpace($login.Text) -and $password.TextLength -gt 0
        }.GetNewClosure())
        $local = Add-RunnerControl $form ([Windows.Forms.Button]::new()) 16 166 118 28 'Local delivery...'
        $local.DialogResult = 'Retry'
        $form.ActiveControl = $login
        $choice = $form.ShowDialog($Owner)
        if ($choice -eq 'OK') {
            $secret = [Net.NetworkCredential]::new('', $password.Text).SecurePassword
            return @{Login=$login.Text; Password=$secret}
        }
        if ($choice -eq 'Retry' -and [Windows.Forms.MessageBox]::Show($Owner,
            "Wait for the authorized site process on this computer to deliver the registration for $Origin?",
            'Confirm local delivery','YesNo','Question','Button2') -eq 'Yes') {
            return @{LocalDelivery=$true}
        }
    } finally {
        if ($password) { $password.Clear() }
        $form.Dispose()
    }
}

function Invoke-RunnerGraphicalSetup([string]$Server, [bool]$SystemOperations, [string]$CodexExe) {
    [Windows.Forms.Application]::EnableVisualStyles()
    $origin = Get-RunnerSiteOrigin $Server
    if (!$origin) {
        $null = [Windows.Forms.MessageBox]::Show('Enter an HTTPS site root or an explicit http://127.0.0.1:port.',
            'TiyLoop Runner','OK','Warning')
        return 2
    }
    $account = Select-RunnerDesktopUser $origin
    if (!$account) { return 2 }

    $progressForm = New-RunnerForm 'TiyLoop Runner - Installation' 130
    try {
        $progressForm.ControlBox = $false
        $site = Add-RunnerControl $progressForm ([Windows.Forms.TextBox]::new()) 16 16 466 24 $origin
        $site.ReadOnly = $true
        $progressLabel = Add-RunnerControl $progressForm ([Windows.Forms.Label]::new()) 16 52 466 64 'Checking installation...'
        $progressForm.Show()
        $settings = @{
            Server=$origin
            DesktopUserSid=$account.SID.Value
            SystemOperations=$SystemOperations
            ProgramFiles64=[Environment]::GetFolderPath('ProgramFiles')
            ProgramData=[Environment]::GetFolderPath('CommonApplicationData')
            SiteInteraction=@{
                SignIn={ param($Site) Show-RunnerSiteSignIn $Site $progressForm }
                ConfirmOwner={
                    param($Site,$LoginName)
                    return [Windows.Forms.MessageBox]::Show($progressForm,
                        "Site: $Site`r`nSite account: $LoginName`r`n`r`nRegister this computer?",
                        'Confirm registration','YesNo','Question','Button2') -eq 'Yes'
                }
            }
            Step={
                param($Stage,$Layout,$Arguments)
                $progressLabel.Text = switch ($Stage) {
                    elevation {'Checking administrator approval...'}
                    inventory {'Checking the existing installation...'}
                    owner {'Checking site authentication...'}
                    protectedFiles {'Installing package files...'}
                    install {'Creating the Windows services...'}
                    permissions {'Setting installation permissions...'}
                    binding {'Registering this computer...'}
                    start {'Starting the Windows services...'}
                    status {'Checking background and desktop readiness...'}
                }
                $progressLabel.Refresh()
                [Windows.Forms.Application]::DoEvents()
                Invoke-LocalSetupStep $Stage $Layout $Arguments
            }
        }
        if ($CodexExe) { $settings.DesktopCodexExe = $CodexExe }
        $result = Invoke-RunnerSetup @settings
        $icon = if ($result.code -in 0,9) { 'Information' } else { 'Warning' }
        $stageSummary = "Stage: $($result.stage)`r`nCompleted: $($result.completed -join ', ')"
        $null = [Windows.Forms.MessageBox]::Show($progressForm,
            "$($result.reason)`r`n`r`n$stageSummary", 'TiyLoop Runner','OK',$icon)
        # The NSIS parent recognizes only an explicit completion signal.
        if ($result.code -eq 0) { return 100 }
        return $result.code
    } finally { $progressForm.Dispose() }
}
