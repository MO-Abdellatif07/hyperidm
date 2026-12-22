; HyperIDM Inno Setup 6 Installer Script
; Builds a standalone Windows x64 setup executable (HyperIDM-Setup.exe)

#ifndef MyAppVersion
  #define MyAppVersion "1.2.0"
#endif
#ifndef SourceDir
  #define SourceDir "..\dist\installer-stage"
#endif
#ifndef OutputDir
  #define OutputDir "..\dist"
#endif

[Setup]
AppId={{7D9E4C5A-8B3F-4E21-9A64-2F1E5C8D3B01}
AppName=HyperIDM
AppVersion={#MyAppVersion}
AppPublisher=HyperIDM
AppPublisherURL=https://github.com/MO-Abdellatif07/hyperidm
AppSupportURL=https://github.com/MO-Abdellatif07/hyperidm/issues
AppUpdatesURL=https://github.com/MO-Abdellatif07/hyperidm/releases
DefaultDirName={autopf}\HyperIDM
DefaultGroupName=HyperIDM
AllowNoIcons=yes
LicenseFile=..\LICENSE
OutputDir={#OutputDir}
OutputBaseFilename=HyperIDM-Setup
SetupIconFile=..\cmd\hyperidm\assets\hyperidm.ico
UninstallDisplayIcon={app}\HyperIDM.exe
Compression=lzma2/ultra64
SolidCompression=yes
WizardStyle=modern
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
CloseApplications=yes
RestartApplications=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked
Name: "autostart"; Description: "Launch HyperIDM silently in the system tray on Windows startup"; GroupDescription: "Startup & Integration:"; Flags: unchecked
Name: "protocolhandler"; Description: "Register hyperidm:// URL protocol handler"; GroupDescription: "Startup & Integration:"; Flags: checkedonce

[Files]
Source: "{#SourceDir}\HyperIDM.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#SourceDir}\bin\yt-dlp.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "{#SourceDir}\browser-extension\*"; DestDir: "{app}\browser-extension"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#SourceDir}\Start-HyperIDM-Background.bat"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#SourceDir}\README-WINDOWS.txt"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\HyperIDM"; Filename: "{app}\HyperIDM.exe"
Name: "{group}\HyperIDM (Start in Tray)"; Filename: "{app}\HyperIDM.exe"; Parameters: "--minimized"
Name: "{group}\Browser Extension Folder"; Filename: "{app}\browser-extension"
Name: "{group}\{cm:UninstallProgram,HyperIDM}"; Filename: "{uninstallexe}"
Name: "{autodesktop}\HyperIDM"; Filename: "{app}\HyperIDM.exe"; Tasks: desktopicon

[Registry]
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "HyperIDM"; ValueData: """{app}\HyperIDM.exe"" --minimized"; Tasks: autostart; Flags: uninsdeletevalue
Root: HKA; Subkey: "Software\Classes\hyperidm"; ValueType: string; ValueName: ""; ValueData: "URL:HyperIDM Protocol"; Tasks: protocolhandler; Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\hyperidm"; ValueType: string; ValueName: "URL Protocol"; ValueData: ""; Tasks: protocolhandler; Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\hyperidm\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: """{app}\HyperIDM.exe"",0"; Tasks: protocolhandler; Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\hyperidm\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\HyperIDM.exe"" ""%1"""; Tasks: protocolhandler; Flags: uninsdeletekey

[Run]
Filename: "{app}\HyperIDM.exe"; Description: "{cm:LaunchProgram,HyperIDM}"; Flags: nowait postinstall skipifsilent

[Code]
procedure ShutdownRunningHyperIDM();
var
  Http: Variant;
begin
  try
    Http := CreateOleObject('WinHttp.WinHttpRequest.5.1');
    Http.SetTimeouts(500, 500, 500, 500);
    Http.Open('POST', 'http://127.0.0.1:16888/api/app/shutdown', False);
    Http.Send('');
    Sleep(350);
  except
  end;
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  ShutdownRunningHyperIDM();
  Result := '';
end;

function InitializeUninstall(): Boolean;
begin
  ShutdownRunningHyperIDM();
  Result := True;
end;
