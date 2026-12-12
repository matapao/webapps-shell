; WebApps for Windows, or an app's own installer of it: a per-user wizard installer (no administrator needed). Either
; installs WebApps, or updates the WebApps already there (one AppId), and its Start menu entry opens WebApps.
; build.sh compiles it once per architecture:
;   iscc /DArch=x64 /DVersion=0.1.0 /DStage=x64 /DStem=webapps-shell /DFirstArgs=open /DFirstTitle=WebApps webapps-shell.iss
; Stage: the folder with webapps-shell.exe, icon.ico and, for an app, apps\<its id>, which WebApps adds to the apps it
; has as it starts. Stem and FileVersion: the setup's file name (webapps-shell, or the app's id and version). FirstArgs
; and FirstTitle: what the Finished page opens (open, or open -app <its id>), and its name.
; Steps: Welcome, Select Destination, Ready, Installing, Finished (with "Open <FirstTitle>").

#ifndef Arch
  #define Arch "x64"
#endif
#ifndef Version
  #define Version "0.1.0"
#endif
#ifndef Stage
  #define Stage "."
#endif
#ifndef FileVersion
  #define FileVersion Version
#endif
#ifndef Stem
  #define Stem "webapps-shell"
#endif
#ifndef FirstArgs
  #define FirstArgs "open"
#endif
#ifndef FirstTitle
  #define FirstTitle "WebApps"
#endif
#define Title "WebApps"
#if Arch == "arm64"
  #define Allowed "arm64"
#else
  #define Allowed "x64compatible"
#endif

[Setup]
AppId=webapps-shell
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
; A .webapp file and a webapps: link open with WebApps (the [Registry] entries, the user's own).
ChangesAssociations=yes
Compression=lzma2/max
SolidCompression=yes
OutputDir=out
OutputBaseFilename={#Stem}-{#FileVersion}-windows-{#Arch}-setup

[InstallDelete]
; What an installer carried before goes, so what this one carries is all there is; what WebApps added stays in it.
Type: filesandordirs; Name: "{app}\apps"

[Files]
Source: "{#Stage}\webapps-shell.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\icon.ico"; DestDir: "{app}"; Flags: ignoreversion
; The app it carries, which the program installs when it opens.
Source: "{#Stage}\apps\*"; DestDir: "{app}\apps"; Flags: ignoreversion recursesubdirs createallsubdirs skipifsourcedoesntexist

[Icons]
; The shortcut runs "webapps-shell.exe open": start WebApps if it isn't running, then open it in the browser. Its
; console window starts minimized, since it only waits for WebApps to answer.
Name: "{autoprograms}\{#Title}"; Filename: "{app}\webapps-shell.exe"; Parameters: "open"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Flags: runminimized

[Registry]
; A .webapp file (an app's package) and a webapps: link (an app to install, on a site) open with WebApps, which offers
; the app to install: "webapps-shell.exe open <the file or the link>". The user's own classes, gone with WebApps.
Root: HKCU; Subkey: "Software\Classes\.webapp"; ValueType: string; ValueName: ""; ValueData: "WebApps.App"; Flags: uninsdeletevalue
Root: HKCU; Subkey: "Software\Classes\WebApps.App"; ValueType: string; ValueName: ""; ValueData: "WebApps app"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Classes\WebApps.App\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\icon.ico,0"
Root: HKCU; Subkey: "Software\Classes\WebApps.App\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\webapps-shell.exe"" open ""%1"""
Root: HKCU; Subkey: "Software\Classes\webapps"; ValueType: string; ValueName: ""; ValueData: "URL:WebApps link"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Classes\webapps"; ValueType: string; ValueName: "URL Protocol"; ValueData: ""
Root: HKCU; Subkey: "Software\Classes\webapps\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\icon.ico,0"
Root: HKCU; Subkey: "Software\Classes\webapps\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\webapps-shell.exe"" open ""%1"""

[Run]
Filename: "{app}\webapps-shell.exe"; Parameters: "{#FirstArgs}"; Description: "Open {#FirstTitle}"; Flags: postinstall nowait skipifsilent runminimized

[UninstallDelete]
Type: filesandordirs; Name: "{app}\apps"
Type: files; Name: "{app}\start-menu-name"

[UninstallRun]
; Stop the shell if it is running, so its program can be removed. Your data in %LocalAppData%\webapps-shell is kept.
Filename: "{sys}\taskkill.exe"; Parameters: "/F /IM webapps-shell.exe"; Flags: runhidden; RunOnceId: "StopShell"

[Code]
// The person may have given WebApps a name of their own (its settings), which its Start menu entry took: the program
// keeps that name in start-menu-name beside it, and the entry goes with the rest.
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Name: AnsiString;
begin
  if (CurUninstallStep = usUninstall) and LoadStringFromFile(ExpandConstant('{app}\start-menu-name'), Name) then
    DeleteFile(ExpandConstant('{autoprograms}\') + Trim(UTF8Decode(Name)) + '.lnk');
end;
