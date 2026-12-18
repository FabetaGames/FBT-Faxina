#!/usr/bin/env bash
# Gera build/Faxina.exe e o instalador build/Faxina-Setup-<versão>.exe.
# Requisitos (Linux): Go 1.22+, nsis (makensis) e, para regerar o ícone/manifesto,
# binutils-mingw-w64-x86-64 (windres).
set -euo pipefail
cd "$(dirname "$0")"

if command -v x86_64-w64-mingw32-windres >/dev/null; then
  (cd build && x86_64-w64-mingw32-windres --preprocessor=cpp --preprocessor-arg=-P \
    -O coff faxina.rc -o ../rsrc_windows_amd64.syso)
fi

GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o build/Faxina.exe .
(cd build && makensis -V2 installer.nsi)
ls -la build/*.exe
