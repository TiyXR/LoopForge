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
  MessageBox MB_ICONSTOP|MB_OK "Installation unavailable. Service execution and desktop readiness are not integrated." /SD IDOK
  SetErrorLevel 8
  Abort
FunctionEnd

Section
  ; Compile the exact payload without allowing extraction on this candidate.
  SetOutPath "$PROGRAMFILES64\TiyLoop\Runner"
  SetOverwrite off
  File "${PAYLOAD}\agentflow-runner.exe"
  File "${PAYLOAD}\agentflow-gate-mcp.exe"
  File "..\..\LICENSE"
  File "go-winio-LICENSE.txt"
  File "x-sys-LICENSE.txt"
  File "NSIS-LICENSE.txt"
  File "install.ps1"
  SetErrorLevel 8
  Abort
SectionEnd
