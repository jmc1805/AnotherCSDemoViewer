@echo off
rem run.bat - one-click launcher (Windows). Double-click opens this in a cmd
rem window; closing the window or Ctrl+C stops the server. Starts the web app
rem (bin\server.exe) and opens it in your browser. Keep in lockstep with run.sh.
cd /d "%~dp0"
if not exist bin\server.exe (
    echo bin\server.exe is not built yet - run build.bat first ^(needs Go^).
    pause
    exit /b 1
)
bin\server.exe --open
pause
