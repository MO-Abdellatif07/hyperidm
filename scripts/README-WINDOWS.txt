HyperIDM — Portable Windows Edition (x64)
=========================================

1. Run HyperIDM.exe directly (Windows 10 / Windows 11).
   - Uses the built-in Microsoft Edge WebView2 desktop window (or Edge/Chrome --app mode fallback).
   - Zero DLLs or external installers required.
   - Downloads are organized into %USERPROFILE%\Downloads\HyperIDM\<Category>.

2. Optional Background Service Mode:
   - Run Start-HyperIDM-Background.bat or toggle "Launch HyperIDM silently on Windows startup" in Options.

3. Installing the Chrome / Microsoft Edge Extension:
   - Open edge://extensions (Microsoft Edge) or chrome://extensions (Google Chrome).
   - Enable "Developer mode".
   - Click "Load unpacked" and select the "browser-extension" folder included in this package.
   - Ensure HyperIDM is running (default loopback port: 16888).
