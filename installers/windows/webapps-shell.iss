; WebApps Shell for Windows: a per-user wizard installer (no administrator needed).
; build.sh compiles it once per architecture:
;   iscc /DArch=x64 /DVersion=0.1.0 /DStage=x64 webapps-shell.iss   (Stage: the folder with webapps-shell.exe and webapps-shell.ico)
; Steps: Welcome, Select Destination, Ready, Installing, Finished (with "Open WebApps Shell").

#ifndef Arch
  #define Arch "x64"
#endif
#ifndef Version
  #define Version "0.1.0"
#endif
#ifndef Stage
  #define Stage "."
#endif
#if Arch == "arm64"
  #define Allowed "arm64"
#else
  #define Allowed "x64compatible"
#endif

[Setup]
AppId=WebAppsShell
AppName=WebApps Shell
AppVersion={#Version}
AppVerName=WebApps Shell {#Version}
AppPublisher=WebApps Shell
; Per user: {autopf} is %LocalAppData%\Programs, the Start menu and the uninstall entry are the user's own.
PrivilegesRequired=lowest
DefaultDirName={autopf}\WebApps Shell
DisableWelcomePage=no
DisableDirPage=no
DisableProgramGroupPage=yes
DisableReadyPage=no
ArchitecturesAllowed={#Allowed}
ArchitecturesInstallIn64BitMode={#Allowed}
WizardStyle=modern
SetupIconFile={#Stage}\webapps-shell.ico
UninstallDisplayIcon={app}\webapps-shell.ico
UninstallDisplayName=WebApps Shell
CloseApplications=force
Compression=lzma2/max
SolidCompression=yes
OutputDir=out
OutputBaseFilename=webapps-shell-{#Version}-windows-{#Arch}-setup

[Files]
Source: "{#Stage}\webapps-shell.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\webapps-shell.ico"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
; The shortcut runs "webapps-shell.exe open": start the shell if it isn't running, then open it in the browser.
; Its console window starts minimized, since it only waits for the shell to answer.
Name: "{autoprograms}\WebApps Shell"; Filename: "{app}\webapps-shell.exe"; Parameters: "open"; WorkingDir: "{app}"; IconFilename: "{app}\webapps-shell.ico"; Flags: runminimized

[Run]
Filename: "{app}\webapps-shell.exe"; Parameters: "open"; Description: "Open WebApps Shell"; Flags: postinstall nowait skipifsilent runminimized

[UninstallRun]
; Stop the shell if it is running, so its program can be removed. Your data in %LocalAppData%\webapps-shell is kept.
Filename: "{sys}\taskkill.exe"; Parameters: "/F /IM webapps-shell.exe"; Flags: runhidden; RunOnceId: "StopShell"
