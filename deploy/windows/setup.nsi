Unicode true
SetCompressor zlib
RequestExecutionLevel admin
Name "TiyLoop Runner ${VERSION} (compile check)"
OutFile "${OUTPUT}"
VIProductVersion "${VERSION}"
VIAddVersionKey "ProductName" "TiyLoop Runner"
VIAddVersionKey "FileDescription" "Runner setup - installation disabled"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "See bundled licenses"

; Unconditional, including /S. No command line or build flag can enable setup.
Function .onInit
  MessageBox MB_ICONSTOP|MB_OK "Installation unavailable. Local site provisioning for Control\bind.once is unavailable." /SD IDOK
  SetErrorLevel 13
  Abort
FunctionEnd

Section
  ; Compile the exact payload without allowing extraction on this candidate.
  InitPluginsDir
  SetOutPath "$PLUGINSDIR"
  SetOverwrite off
  File "${PAYLOAD}\agentflow-runner.exe"
  File "${PAYLOAD}\agentflow-gate-mcp.exe"
  File "..\..\LICENSE"
  File "..\..\cmd\agentflow-runner\service_go_winio_LICENSE.txt"
  File "x-sys-LICENSE.txt"
  File "NSIS-LICENSE.txt"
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
