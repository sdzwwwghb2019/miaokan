@echo off
rem Miaokan (LiteV) Windows build script.
rem Needs Go 1.23+; the icon resource step needs rsrc (go install github.com/akavel/rsrc@latest).
rem The .syso step can be skipped if rsrc_windows_amd64.syso already exists and the icon did not change.
setlocal
set GOOS=windows
set GOARCH=amd64
set CGO_ENABLED=0
where rsrc >nul 2>nul
if %ERRORLEVEL%==0 (
    rsrc -arch amd64 -ico assets\icon.ico -o rsrc_windows_amd64.syso
) else (
    echo rsrc not found, using existing rsrc_windows_amd64.syso
)
go build -ldflags "-H windowsgui -s -w" -o LiteV.exe .
endlocal
