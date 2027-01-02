@echo off
cd /d "%~dp0"

:: 1. Khoi dong icon khay he thong rewards-tray.exe (neu chua chay)
tasklist /FI "IMAGENAME eq rewards-tray.exe" 2>nul | find /I "rewards-tray.exe" >nul
if errorlevel 1 (
    if exist "%~dp0rewards-tray.exe" (
        start "" "%~dp0rewards-tray.exe"
    )
)

:: 2. Mo giao dien dieu khien Fluent/Apple dark glass
if exist ".venv\Scripts\pythonw.exe" (
    start "" ".venv\Scripts\pythonw.exe" "%~dp0app_web_server.py"
) else (
    start "" pythonw "%~dp0app_web_server.py"
)
exit /b 0
