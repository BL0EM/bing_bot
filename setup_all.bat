@echo off
setlocal
cd /d "%~dp0"
title Cai dat Cong cu kiem tien tieu vat

echo ============================================================
echo   CAI DAT TU DONG - CONG CU KIEM TIEN TIEU VAT (1-CLICK)
echo ============================================================
echo.

echo [1/3] Cai dat moi truong Python & Patchright...
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0setup.ps1" -SkipLogin -SkipTaskScheduler
if errorlevel 1 (
    echo [LOI] Khong cai duoc Python/.venv. Hay cai Python 3.9+ va tick "Add to PATH".
    pause
    exit /b 1
)

echo.
echo [2/3] Cai dat & build Browser Worker (Node.js)...
pushd "%~dp0browser-worker"
call npm install
if errorlevel 1 (
    popd
    echo [LOI] Khong chay duoc npm install. Hay cai Node.js LTS truoc.
    pause
    exit /b 1
)
call npm run build
if errorlevel 1 (
    popd
    echo [LOI] Build browser-worker that bai.
    pause
    exit /b 1
)
popd

echo.
echo [3/3] Hoan tat! Dang mo giao dien Cong cu kiem tien tieu vat...
echo       (Lan dau hay bam nut "Dang nhap tai khoan Microsoft" tren giao dien)
call "%~dp0run_tool.bat"
exit /b 0
