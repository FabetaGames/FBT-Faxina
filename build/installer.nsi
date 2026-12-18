Unicode true
!include "MUI2.nsh"

!define APPNAME "Faxina"
!define APPVER "1.0.0"
!define UNINSTKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\Faxina"

Name "${APPNAME}"
OutFile "Faxina-Setup-${APPVER}.exe"
InstallDir "$LOCALAPPDATA\Programs\Faxina"
InstallDirRegKey HKCU "Software\Faxina" "InstallDir"
RequestExecutionLevel user
SetCompressor /SOLID lzma
BrandingText "Faxina ${APPVER}"

VIProductVersion "1.0.0.0"
VIAddVersionKey /LANG=1046 "ProductName" "Faxina"
VIAddVersionKey /LANG=1046 "FileDescription" "Instalador do Faxina"
VIAddVersionKey /LANG=1046 "FileVersion" "${APPVER}"
VIAddVersionKey /LANG=1046 "LegalCopyright" "Uso pessoal"

!define MUI_ICON "faxina.ico"
!define MUI_UNICON "faxina.ico"
!define MUI_ABORTWARNING
!define MUI_WELCOMEPAGE_TITLE "Instalar o Faxina"
!define MUI_WELCOMEPAGE_TEXT "O Faxina analisa as unidades do seu computador e mostra tudo o que pode ser apagado sem perder nada importante.$\r$\n$\r$\nNada é apagado sem a sua confirmação.$\r$\n$\r$\nClique em Avançar para continuar."
!define MUI_FINISHPAGE_RUN "$INSTDIR\Faxina.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Abrir o Faxina agora"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "PortugueseBR"

Section "Faxina" SecMain
  SectionIn RO
  nsExec::Exec 'taskkill /IM Faxina.exe /F'
  Sleep 500
  SetOutPath "$INSTDIR"
  File "Faxina.exe"
  File "faxina.ico"
  WriteUninstaller "$INSTDIR\Desinstalar.exe"

  CreateShortcut "$SMPROGRAMS\Faxina.lnk" "$INSTDIR\Faxina.exe" "" "$INSTDIR\faxina.ico" 0
  CreateShortcut "$DESKTOP\Faxina.lnk" "$INSTDIR\Faxina.exe" "" "$INSTDIR\faxina.ico" 0

  WriteRegStr HKCU "Software\Faxina" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayName" "Faxina - Limpeza de disco"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayVersion" "${APPVER}"
  WriteRegStr HKCU "${UNINSTKEY}" "Publisher" "Faxina"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayIcon" "$INSTDIR\faxina.ico"
  WriteRegStr HKCU "${UNINSTKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTKEY}" "UninstallString" '"$INSTDIR\Desinstalar.exe"'
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoRepair" 1
  WriteRegDWORD HKCU "${UNINSTKEY}" "EstimatedSize" 8000
SectionEnd

Section "Uninstall"
  nsExec::Exec 'taskkill /IM Faxina.exe /F'
  Sleep 500
  Delete "$INSTDIR\Faxina.exe"
  Delete "$INSTDIR\faxina.ico"
  Delete "$INSTDIR\Desinstalar.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\Faxina.lnk"
  Delete "$DESKTOP\Faxina.lnk"
  RMDir /r "$LOCALAPPDATA\Faxina"
  DeleteRegKey HKCU "${UNINSTKEY}"
  DeleteRegKey HKCU "Software\Faxina"
SectionEnd
