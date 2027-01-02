@echo off
rem Build the bundled Go helper sidecar with the same flags as CI.
rem tauri.conf.json invokes this script instead of inlining the command:
rem Tauri runs hooks through cmd.exe, and its Rust command-line builder
rem backslash-escapes embedded double quotes, so `-ldflags "-s -w"` inline
rem reached go as \"-s and failed flag parsing.
setlocal
if not exist "src-tauri\binaries" mkdir "src-tauri\binaries"
set "OUT=src-tauri\binaries\freev6-helper-x86_64-pc-windows-msvc.exe"
set "STAGE=src-tauri\binaries\freev6-helper-x86_64-pc-windows-msvc.build.exe"
if exist "%STAGE%" del /q "%STAGE%"
go build -trimpath -buildvcs=false -ldflags "-s -w" -o "%STAGE%" ./cmd/freev6-helper
if errorlevel 1 exit /b 1
move /Y "%STAGE%" "%OUT%" >nul
if errorlevel 1 exit /b 1
