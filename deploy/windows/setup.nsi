Unicode true
!include "MUI2.nsh"
!include "nsDialogs.nsh"
!include "StrFunc.nsh"
${StrLoc}

SetCompressor zlib
RequestExecutionLevel admin
Name "TiyLoop Runner ${VERSION}"
OutFile "${OUTPUT}"
VIProductVersion "${VERSION}"
VIAddVersionKey "ProductName" "TiyLoop Runner"
VIAddVersionKey "FileDescription" "Runner setup"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "See bundled licenses"

!ifndef DEFAULT_SITE
  !define DEFAULT_SITE ""
!endif

Var Site
Var SiteInput
Var SystemOperations
Var SystemInput

Page custom ShowSettings ReadSettings
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Function .onInit
  ; Setup requires an interactive owner decision.
  IfSilent 0 interactive
  SetErrorLevel 2
  Abort
interactive:
  StrCpy $Site "${DEFAULT_SITE}"
  StrCpy $SystemOperations 0
FunctionEnd

Function ShowSettings
  !insertmacro MUI_HEADER_TEXT "Runner settings" "Review settings before signing in and registering."
  nsDialogs::Create 1018
  Pop $0
  StrCmp $0 error 0 +3
  SetErrorLevel 14
  Quit
  ${NSD_CreateLabel} 0 0 100% 12u "Site root"
  Pop $0
  ${NSD_CreateText} 0 14u 100% 14u "$Site"
  Pop $SiteInput
  SendMessage $SiteInput ${EM_SETLIMITTEXT} 320 0
  ${NSD_CreateLabel} 0 34u 100% 23u "Confirm the signed-in Windows desktop account in the next window."
  Pop $0
  ${NSD_CreateCheckbox} 0 64u 100% 13u "Allow explicitly authorized system operations"
  Pop $SystemInput
  ${NSD_SetState} $SystemInput $SystemOperations
  nsDialogs::Show
FunctionEnd

Function ReadSettings
  ${NSD_GetText} $SiteInput $Site
  ${NSD_GetState} $SystemInput $SystemOperations
  ; Only a root address can enter the child command line. Reject user info,
  ; path components and other free-form input before passing it to PowerShell.
  StrCpy $0 $Site 8
  StrCmp $0 "https://" https
  StrCpy $0 $Site 17
  StrCmpS $0 "http://127.0.0.1:" 0 invalid
  StrCpy $1 $Site "" 17
  StrCpy $2 "0123456789"
  Goto validate
https:
  StrCpy $1 $Site "" 8
  StrCpy $0 $1 1 -1
  StrCmp $0 "/" 0 authority
  StrCpy $1 $1 -1
authority:
  StrCpy $2 "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz.:-[]"
validate:
  StrCmp $1 "" invalid
next:
  StrCpy $0 $1 1
  StrCmp $0 "" valid
  ${StrLoc} $3 $2 $0 ">"
  StrCmp $3 "" invalid
  StrCpy $1 $1 "" 1
  Goto next
valid:
  Return
invalid:
  MessageBox MB_ICONEXCLAMATION|MB_OK "Enter an HTTPS site root or http://127.0.0.1:port."
  Abort
FunctionEnd

Function RunSetupWindow
  StrCpy $0 "$WINDIR\Sysnative\WindowsPowerShell\v1.0\powershell.exe"
  ; Two non-secret settings, then the original installer name and optional Codex path.
  StrCpy $1 '"$0" -NoLogo -NoProfile -NonInteractive -STA -File "$PLUGINSDIR\entry.ps1" "$Site" $SystemOperations $CMDLINE'
  !define /math LastChar ${NSIS_MAX_STRLEN} - 1
  StrLen $2 $1
  IntCmp $2 ${LastChar} invalid 0 invalid

  ; NSIS is x86. Allocate STARTUPINFOW (68 bytes), PROCESS_INFORMATION
  ; (16 bytes) and the writable UTF-16 command line used by CreateProcessW.
  System::Call '*(i 68, p 0, p 0, p 0, i 0, i 0, i 0, i 0, i 0, i 0, i 0, i 0, &i2 0, &i2 0, p 0, p 0, p 0, p 0) p .r2'
  System::Call '*(p 0, p 0, i 0, i 0) p .r3'
  System::Call '*(&w${NSIS_MAX_STRLEN} r1) p .r6'
  StrCmp $2 0 free
  StrCmp $3 0 free
  StrCmp $6 0 free
  ; CREATE_NO_WINDOW, with the current token and no inherited handles.
  System::Call 'kernel32::CreateProcessW(w r0, p r6, p 0, p 0, i 0, i 0x08000000, p 0, p 0, p r2, p r3) i .r7'
  StrCmp $7 0 free
  System::Call '*$3(p .r4, p .r5, i, i)'
  System::Call 'kernel32::CloseHandle(p r5)'
  System::Call 'kernel32::WaitForSingleObject(p r4, i -1) i .r7'
  StrCmp $7 0 0 close
  System::Call 'kernel32::GetExitCodeProcess(p r4, *i .r8) i .r7'
  Goto finish
close:
  StrCpy $7 0
finish:
  System::Call 'kernel32::CloseHandle(p r4)'
  Goto release
free:
  StrCpy $7 0
release:
  System::Free $6
  System::Free $3
  System::Free $2
  StrCmp $7 0 failed
  Push $8
  Return
invalid:
  Push 2
  Return
failed:
  Push 14
FunctionEnd

Section
  InitPluginsDir
  SetOutPath "$PLUGINSDIR"
  SetOverwrite off
  File "${PAYLOAD}\agentflow-runner.exe"
  File "${PAYLOAD}\agentflow-gate-mcp.exe"
  File "..\..\LICENSE"
  File "..\..\cmd\agentflow-runner\service_go_winio_LICENSE.txt"
  File "x-sys-LICENSE.txt"
  File "NSIS-LICENSE.txt"
  File "provision.ps1"
  File "install.ps1"
  File "entry.ps1"
  File "ui.ps1"
  IfErrors failed
  HideWindow
  Call RunSetupWindow
  Pop $0
  StrCmp $0 100 done
  StrCmp $0 0 failed
  StrCmp $0 14 failed
  SetErrorLevel $0
  Quit
failed:
  MessageBox MB_ICONSTOP|MB_OK "Setup could not complete. Check the last installation stage before retrying."
  SetErrorLevel 14
  Quit
done:
  SetErrorLevel 0
  Quit
SectionEnd
