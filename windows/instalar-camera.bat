@echo off
setlocal
cd /d "%~dp0"
net session >nul 2>&1
if %errorLevel% neq 0 (
    powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
    exit /b
)
regsvr32.exe /s "%~dp0kaxcam-vcam.dll"
if %errorLevel% equ 0 (
    echo Camera virtual kaxcam registrada com sucesso no Windows.
) else (
    echo Falha ao registrar kaxcam-vcam.dll (codigo %errorLevel%).
    pause
)
