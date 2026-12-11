; WebApps Shell for Windows, or an app with it: a per-user wizard installer (no administrator needed).
; build.sh compiles it once per architecture:
;   iscc /DArch=x64 /DVersion=0.1.0 /DStage=x64 /DTitle="WebApps Shell" /DStem=webapps-shell /DOpenArgs=open webapps-shell.iss
; Stage: the folder with webapps-shell.exe, icon.ico and, for an app, apps\<its id>. Title, Stem and OpenArgs: what is
; installed, its files' and its entries' name, and what its icon runs (open, or open -app <its id>).
; Steps: Welcome, Select Destination, Ready, Installing, Finished (with "Open <Title>").

#ifndef Arch
  #define Arch "x64"
#endif
#ifndef Version
  #define Version "0.1.0"
#endif
#ifndef Stage
  #define Stage "."
#endif
#ifndef Title
  #define Title "WebApps Shell"
#endif
#ifndef Stem
  #define Stem "webapps-shell"
#endif
#ifndef OpenArgs
  #define OpenArgs "open"
#endif
#if Arch == "arm64"
  #define Allowed "arm64"
#else
  #define Allowed "x64compatible"
#endif

[Setup]
AppId={#Stem}
AppName={#Title}
AppVersion={#Version}
AppVerName={#Title} {#Version}
AppPublisher={#Title}
; Per user: {autopf} is %LocalAppData%\Programs, the Start menu and the uninstall entry are the user's own.
PrivilegesRequired=lowest
DefaultDirName={autopf}\{#Title}
DisableWelcomePage=no
DisableDirPage=no
DisableProgramGroupPage=yes
DisableReadyPage=no
ArchitecturesAllowed={#Allowed}
ArchitecturesInstallIn64BitMode={#Allowed}
WizardStyle=modern
SetupIconFile={#Stage}\icon.ico
UninstallDisplayIcon={app}\icon.ico
UninstallDisplayName={#Title}
CloseApplications=force
Compression=lzma2/max
SolidCompression=yes
OutputDir=out
OutputBaseFilename={#Stem}-{#Version}-windows-{#Arch}-setup

[InstallDelete]
; An app it carried before goes, so what it carries now is all there is.
Type: filesandordirs; Name: "{app}\apps"

[Files]
Source: "{#Stage}\webapps-shell.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\icon.ico"; DestDir: "{app}"; Flags: ignoreversion
; The app it carries, which the program installs when it opens.
Source: "{#Stage}\apps\*"; DestDir: "{app}\apps"; Flags: ignoreversion recursesubdirs createallsubdirs skipifsourcedoesntexist

[Icons]
; The shortcut runs "webapps-shell.exe open" (or "open -app <id>"): start the shell if it isn't running, then open it
; in the browser. Its console window starts minimized, since it only waits for the shell to answer.
Name: "{autoprograms}\{#Title}"; Filename: "{app}\webapps-shell.exe"; Parameters: "{#OpenArgs}"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Flags: runminimized

[Run]
Filename: "{app}\webapps-shell.exe"; Parameters: "{#OpenArgs}"; Description: "Open {#Title}"; Flags: postinstall nowait skipifsilent runminimized

[UninstallDelete]
Type: filesandordirs; Name: "{app}\apps"

[UninstallRun]
; Stop the shell if it is running, so its program can be removed. Your data in %LocalAppData%\webapps-shell is kept.
Filename: "{sys}\taskkill.exe"; Parameters: "/F /IM webapps-shell.exe"; Flags: runhidden; RunOnceId: "StopShell"
