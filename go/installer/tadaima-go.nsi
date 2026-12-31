; Tadaima — per-user, no-admin Windows installer (NSIS 3.x, Unicode)
; Build via go/scripts/build.ps1 or directly:
;   makensis /DVERSION=1.0.0 /DSRCDIR=..\build /DINSTALLER_OUT=..\build\tadaima-go-setup.exe tadaima-go.nsi

Unicode true
RequestExecutionLevel user
SetCompressor /SOLID lzma
!include "MUI2.nsh"
!define MUI_ICON "..\assets\icon.ico"
!define MUI_UNICON "..\assets\icon.ico"

!ifndef VERSION
  !define VERSION "1.0.0"
!endif
!ifndef SRCDIR
  !define SRCDIR "..\build"
!endif
!ifndef INSTALLER_OUT
  !define INSTALLER_OUT "..\build\tadaima-go-setup.exe"
!endif

Name "Tadaima ${VERSION}"
OutFile "${INSTALLER_OUT}"
InstallDir "$LOCALAPPDATA\Programs\tadaima"
InstallDirRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "InstallLocation"
BrandingText "Tadaima — lightweight Discord Rich Presence host"

!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Section "Tadaima (required)" SEC_MAIN
  SectionIn RO
  SetOutPath "$INSTDIR"

  ; Stop a running copy so files can be replaced cleanly — a running
  ; executable cannot be opened for writing, so the install would fail.
  ; Ask first (a clean exit also removes the tray icon), give it a moment,
  ; then force whatever is left.
  ExecWait '"$SYSDIR\taskkill.exe" /IM tadaima.exe' $0
  Sleep 700
  ExecWait '"$SYSDIR\taskkill.exe" /F /IM tadaima.exe' $0
  Sleep 300
  ; If a copy still survives (e.g. it was started elevated and taskkill
  ; was denied), its file cannot be overwritten — but a running executable
  ; CAN be renamed. Move it aside like the in-app updater does, so the
  ; install never fails on a locked tadaima.exe. The next start removes
  ; the leftover automatically.
  Delete "$INSTDIR\tadaima.exe.old"
  IfFileExists "$INSTDIR\tadaima.exe" 0 tadaima_renamed
    Rename "$INSTDIR\tadaima.exe" "$INSTDIR\tadaima.exe.old"
  tadaima_renamed:

  ; Migrate: remove the predecessor "mrpc" install if present (its autostart
  ; entry would otherwise point at a deleted executable).
  ExecWait '"$SYSDIR\taskkill.exe" /IM mrpc.exe' $0
  Sleep 300
  ExecWait '"$SYSDIR\taskkill.exe" /F /IM mrpc.exe' $0
  Sleep 300
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "mrpc"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\mrpc"
  RMDir /r "$LOCALAPPDATA\Programs\mrpc"

  File "${SRCDIR}\tadaima.exe"
  File "..\assets\icon.ico"
  File "..\assets\icon-disabled.ico"

  ; Start Menu shortcut
  CreateDirectory "$SMPROGRAMS\Tadaima"
  CreateShortcut "$SMPROGRAMS\Tadaima\Tadaima.lnk" "$INSTDIR\tadaima.exe" "" "$INSTDIR\icon.ico"
  CreateShortcut "$SMPROGRAMS\Tadaima\Uninstall Tadaima.lnk" "$INSTDIR\uninstall.exe" "" "$INSTDIR\uninstall.exe"

  ; Per-user uninstall entry (no admin rights needed)
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "DisplayName" "Tadaima (Go)"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "Publisher" "TheBlissless"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "DisplayIcon" "$INSTDIR\icon.ico"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "EstimatedSize" 8000
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima" "NoRepair" 1

  WriteUninstaller "$INSTDIR\uninstall.exe"

  ; Launch the app after an interactive install.
  IfSilent +2
    Exec '"$INSTDIR\tadaima.exe"'
SectionEnd

Section /o "Desktop shortcut" SEC_DESKTOP
  IfSilent +2
    CreateShortcut "$DESKTOP\Tadaima.lnk" "$INSTDIR\tadaima.exe" "" "$INSTDIR\icon.ico"
SectionEnd

LangString DESC_MAIN ${LANG_ENGLISH} "Install the Tadaima tray host and Start Menu shortcuts."
LangString DESC_DESKTOP ${LANG_ENGLISH} "Create a shortcut on the desktop."
!insertmacro MUI_FUNCTION_DESCRIPTION_BEGIN
  !insertmacro MUI_DESCRIPTION_TEXT ${SEC_MAIN} $(DESC_MAIN)
  !insertmacro MUI_DESCRIPTION_TEXT ${SEC_DESKTOP} $(DESC_DESKTOP)
!insertmacro MUI_FUNCTION_DESCRIPTION_END

Section "Uninstall"
  ExecWait '"$SYSDIR\taskkill.exe" /IM tadaima.exe' $0
  Sleep 300
  ExecWait '"$SYSDIR\taskkill.exe" /F /IM tadaima.exe' $0

  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "Tadaima"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\tadaima"

  Delete "$SMPROGRAMS\Tadaima\Tadaima.lnk"
  Delete "$SMPROGRAMS\Tadaima\Uninstall Tadaima.lnk"
  RmDir "$SMPROGRAMS\Tadaima"
  Delete "$DESKTOP\Tadaima.lnk"

  Delete "$INSTDIR\tadaima.exe"
  Delete "$INSTDIR\tadaima.exe.old"
  Delete "$INSTDIR\icon.ico"
  Delete "$INSTDIR\icon-disabled.ico"
  Delete "$INSTDIR\config.json"
  Delete "$INSTDIR\tadaima.log"
  Delete "$INSTDIR\tadaima.log.1"
  Delete "$INSTDIR\tadaima.log.2"
  Delete "$INSTDIR\uninstall.exe"
  RmDir /r "$INSTDIR\plugins"
  RmDir /r "$INSTDIR\presences"
  RmDir /r "$INSTDIR\browser-extension"
  RmDir /r "$INSTDIR\.update"
  RmDir "$INSTDIR"
SectionEnd
