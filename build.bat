@echo off
rem build.bat - convenience wrapper for build.ps1 (the maintained Windows build).
rem Usage: build.bat [-Help]
rem   build.bat        build every Go binary the app is made of into bin\
rem   build.bat -Help  full help
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0build.ps1" %*
exit /b %ERRORLEVEL%
