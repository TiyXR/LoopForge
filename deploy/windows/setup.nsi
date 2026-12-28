Unicode true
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

Function .onInit
  ; Setup requires an interactive owner decision.
  IfSilent 0 interactive
  SetErrorLevel 2
  Abort
interactive:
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
  IfErrors failed
  ClearErrors
  ExecWait '"$WINDIR\Sysnative\WindowsPowerShell\v1.0\powershell.exe" -NoLogo -NoProfile -File "$PLUGINSDIR\entry.ps1"' $0
  IfErrors failed
  StrCmp $0 100 done
  StrCmp $0 0 failed
  StrCmp $0 9 waiting
  MessageBox MB_ICONSTOP|MB_OK "Setup incomplete ($0). Check the last stage before retrying." /SD IDOK
  SetErrorLevel $0
  Abort
waiting:
  MessageBox MB_ICONINFORMATION|MB_OK "Background service ready. Waiting for the designated user to sign in or unlock." /SD IDOK
  SetErrorLevel 9
  Abort
failed:
  SetErrorLevel 14
  Abort
done:
  SetErrorLevel 0
SectionEnd
