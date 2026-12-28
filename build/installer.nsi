Unicode true
RequestExecutionLevel user
Name "FileFindAgent"
OutFile "bin\FileFindAgent-Setup.exe"
InstallDir "$LOCALAPPDATA\Programs\FileFindAgent"
SetCompressor /SOLID lzma
!include "MUI2.nsh"
!include "x64.nsh"
!define MUI_ICON "app.ico"
!define MUI_UNICON "app.ico"
!define UNKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\FileFindAgent"
!define WEBVIEW "Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN "$INSTDIR\FileFindAgent.exe"
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

!macro CheckRunning
  System::Call 'kernel32::OpenMutexW(i 0x100000, i 0, w "wails-app-cc.filefindagent.desktop-sim") p.r0'
  ${If} $0 != 0
    System::Call 'kernel32::CloseHandle(p r0)'
    MessageBox MB_ICONEXCLAMATION|MB_OK "请先在系统托盘中退出 FileFindAgent，再重试。" /SD IDOK
    Abort
  ${EndIf}
!macroend

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP|MB_OK "请使用 64 位 Windows 10 或更高版本。" /SD IDOK
    Abort
  ${EndIf}
  !insertmacro CheckRunning
  SetRegView 32
  ReadRegStr $0 HKLM "${WEBVIEW}" "pv"
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    ReadRegStr $0 HKCU "${WEBVIEW}" "pv"
    ${If} $0 == ""
    ${OrIf} $0 == "0.0.0.0"
      MessageBox MB_ICONQUESTION|MB_YESNO "需要 Microsoft Edge WebView2 运行时。是否打开微软官方下载页？安装运行时后，请重新运行此安装程序。" /SD IDNO IDNO skip
      ExecShell "open" "https://developer.microsoft.com/microsoft-edge/webview2/"
      skip:
      Abort
    ${EndIf}
  ${EndIf}
FunctionEnd

Function un.onInit
  !insertmacro CheckRunning
FunctionEnd

Section
  SetShellVarContext current
  SetOutPath "$INSTDIR"
  File "bin\FileFindAgent.exe"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateShortcut "$SMPROGRAMS\FileFindAgent.lnk" "$INSTDIR\FileFindAgent.exe"
  CreateShortcut "$DESKTOP\FileFindAgent.lnk" "$INSTDIR\FileFindAgent.exe"
  WriteRegStr HKCU "${UNKEY}" "DisplayName" "FileFindAgent"
  WriteRegStr HKCU "${UNKEY}" "DisplayVersion" "0.1.1"
  WriteRegStr HKCU "${UNKEY}" "DisplayIcon" "$INSTDIR\FileFindAgent.exe"
  WriteRegStr HKCU "${UNKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "${UNKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNKEY}" "NoRepair" 1
SectionEnd

Section "Uninstall"
  SetShellVarContext current
  Delete "$SMPROGRAMS\FileFindAgent.lnk"
  Delete "$DESKTOP\FileFindAgent.lnk"
  Delete "$INSTDIR\FileFindAgent.exe"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "${UNKEY}"
  ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "FileFindAgent"
  ${If} $0 == '"$INSTDIR\FileFindAgent.exe"'
    DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "FileFindAgent"
  ${EndIf}
SectionEnd
