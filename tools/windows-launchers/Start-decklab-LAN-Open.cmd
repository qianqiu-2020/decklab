@echo off
setlocal
cd /d "%~dp0"
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0Start-decklab-LAN-Open.ps1" %*
set "decklabExit=%errorlevel%"
if not "%decklabExit%"=="0" pause
exit /b %decklabExit%
