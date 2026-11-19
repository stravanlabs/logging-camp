@echo off
rem Double-click to run Logging Camp on Windows, or pass options through, e.g.
rem   run-windows.cmd -Rebuild
rem   run-windows.cmd -Command show
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0scripts\loggingcamp.ps1" %*
if errorlevel 1 pause
