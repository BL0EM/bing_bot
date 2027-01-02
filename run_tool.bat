@echo off
cd /d "%~dp0"

:: 1. Khoi dong icon khay he thong rewards-tray.exe (neu chua chay)
tasklist /FI "IMAGENAME eq rewards-tray.exe" 2>nul | find /I "rewards-tray.exe" >nul
if errorlevel 1 (
    if exist "%~dp0rewards-tray.exe" (
        start "" "%~dp0rewards-tray.exe"
    )
)

:: 2. Dong phien app_web_server.py cu neu con sot de luon nap giao dien moi nhat
powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*app_web_server.py*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }" >nul 2>&1

:: 3. Mo giao dien dieu khien hoat hinh Material 3 (profile rieng, chan F12/DevTools/chuot phai)
if exist ".venv\Scripts\pythonw.exe" (
    start "" ".venv\Scripts\pythonw.exe" "%~dp0app_web_server.py"
) else (
    start "" pythonw "%~dp0app_web_server.py"
)
exit /b 0
