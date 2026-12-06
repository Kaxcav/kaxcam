@echo off
setlocal
cd /d "%~dp0"
net session >nul 2>&1
if %errorLevel% neq 0 (
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
    exit /b
)
taskkill /F /IM kaxcam.exe >nul 2>&1
regsvr32.exe /u /s "%~dp0kaxcam-vcam.dll"
echo Camera virtual kaxcam removida do Windows.
timeout /t 3 >nul
