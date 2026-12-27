@echo off
setlocal
cd /d "%~dp0"

set PS_ARGS=

:parse_args
if "%~1"=="" goto run
if /i "%~1"=="--debug" (
    set PS_ARGS=%PS_ARGS% -DebugMode
    shift
    goto parse_args
)
if /i "%~1"=="--headed" (
    set PS_ARGS=%PS_ARGS% -DebugMode
    shift
    goto parse_args
)
if /i "%~1"=="--once" (
    set PS_ARGS=%PS_ARGS% -Once
    shift
    goto parse_args
)
if /i "%~1"=="--account" (
    set PS_ARGS=%PS_ARGS% -Account "%~2"
    shift
    shift
    goto parse_args
)
shift
goto parse_args

:run
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0run_until_max.ps1" %PS_ARGS%
pause
