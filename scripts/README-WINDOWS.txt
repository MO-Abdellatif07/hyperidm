HyperIDM v1.2.0 — Portable Windows Edition (x64)
================================================

1. Run HyperIDM.exe directly (Windows 10 / Windows 11).
   - Uses the built-in Microsoft Edge WebView2 desktop window (or Edge/Chrome --app mode fallback).
   - Closing the main window minimizes HyperIDM to the system tray (right-click the tray icon for
     quick actions, speed presets, or Exit; toggle "Minimize to system tray" in Options).
   - Includes pre-bundled bin\yt-dlp.exe for YouTube (videos, playlists, channels), Vimeo, TikTok,
     Twitch, X/Twitter, Reddit, Smooth Streaming, and 1,000+ streaming sites.
   - Native pure-Go concurrent HLS (.m3u8) and MPEG-DASH (.mpd) download engines with pause/resume.
   - Optional subtitle/caption downloading & embedding directly in the Video Quality Picker.
   - Static FFmpeg media muxer downloads automatically on first merge (or via Options -> Install / Update).
   - In-app GitHub Release update checks available under Options -> Application Updates.
   - Downloads are organized into %USERPROFILE%\Downloads\HyperIDM\<Category>.

2. Optional Background Tray Mode:
   - Run Start-HyperIDM-Background.bat (uses --minimized) or toggle "Launch HyperIDM silently on
     Windows startup" in Options.

3. Installing / Updating the Chrome & Microsoft Edge Extension:
   - Open edge://extensions (Microsoft Edge) or chrome://extensions (Google Chrome).
   - Enable "Developer mode".
   - Click "Load unpacked" and select the "browser-extension" folder included in this package.
   - (If upgrading, replace the old folder and click the Reload icon on the extension card.)
   - Ensure HyperIDM is running (default loopback port: 16888).
