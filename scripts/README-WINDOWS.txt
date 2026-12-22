HyperIDM v1.1.0 — Portable Windows Edition (x64)
================================================

1. Run HyperIDM.exe directly (Windows 10 / Windows 11).
   - Uses the built-in Microsoft Edge WebView2 desktop window (or Edge/Chrome --app mode fallback).
   - Includes pre-bundled bin\yt-dlp.exe for YouTube, Vimeo, TikTok, Twitch, X/Twitter, Reddit,
     MPEG-DASH (.mpd), Smooth Streaming, and 1,000+ streaming sites.
   - Native pure-Go concurrent HLS (.m3u8) downloader with AES-128 decryption and pause/resume.
   - Static FFmpeg media muxer downloads automatically on first video merge (or via Options -> Install / Update).
   - Downloads are organized into %USERPROFILE%\Downloads\HyperIDM\<Category>.

2. Optional Background Service Mode:
   - Run Start-HyperIDM-Background.bat or toggle "Launch HyperIDM silently on Windows startup" in Options.

3. Installing / Updating the Chrome & Microsoft Edge Extension:
   - Open edge://extensions (Microsoft Edge) or chrome://extensions (Google Chrome).
   - Enable "Developer mode".
   - Click "Load unpacked" and select the "browser-extension" folder included in this package.
   - (If upgrading from v1.0.0, replace the old folder and click the Reload icon on the extension card.)
   - Ensure HyperIDM is running (default loopback port: 16888).
