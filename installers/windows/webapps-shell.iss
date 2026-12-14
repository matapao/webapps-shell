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
CloseApplications=yes
; A .webapp file and a webapps: link open with WebApps (the [Registry] entries, the user's own).
ChangesAssociations=yes
Compression=lzma2/max
SolidCompression=yes
OutputDir=out
OutputBaseFilename={#Stem}-{#FileVersion}-windows-{#Arch}-setup

[Files]
Source: "{#Stage}\webapps-shell.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\icon.ico"; DestDir: "{app}"; Flags: ignoreversion
; The app it carries, which the program installs when it opens.
Source: "{#Stage}\carried-files"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "{#Stage}\apps\*"; DestDir: "{app}\apps"; Flags: ignoreversion recursesubdirs createallsubdirs skipifsourcedoesntexist

[Icons]
; The shortcut runs "webapps-shell.exe open": start WebApps if it isn't running, then open it in the browser. Its
; console window starts minimized, since it only waits for WebApps to answer.
Name: "{autoprograms}\{#Title}"; Filename: "{app}\webapps-shell.exe"; Parameters: "open"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Flags: runminimized uninsneveruninstall; Check: NeedShortcut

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
Type: files; Name: "{app}\start-menu-name"
Type: files; Name: "{app}\start-menu-sha256"

[Code]
function IsLink(const Path: String): Boolean;
var
  Entry: TFindRec;
begin
  Result := False;
  if FindFirst(Path, Entry) then begin
    Result := (Entry.Attributes and $400) <> 0;
    FindClose(Entry);
  end;
end;

// Only visit real directories. Every carried file must match our earlier receipt.
// Inno's own file log removes the installed files (and only those files) on uninstall.
function CheckCarried(const Dir, Prefix: String; Receipt: TStringList; Remove: Boolean): Boolean;
var
  Entry: TFindRec;
  Path, Rel: String;
begin
  Result := False;
  if IsLink(Dir) then Exit;
  if FindFirst(Dir + '\*', Entry) then begin
    try
      repeat
        if (Entry.Name <> '.') and (Entry.Name <> '..') then begin
          if (Entry.Attributes and $400) <> 0 then Exit;
          Path := Dir + '\' + Entry.Name;
          Rel := Prefix + Entry.Name;
          if (Entry.Attributes and FILE_ATTRIBUTE_DIRECTORY) <> 0 then begin
            if not CheckCarried(Path, Rel + '/', Receipt, Remove) then Exit;
          end else begin
            if Receipt.IndexOf(Lowercase(GetSHA256OfFile(Path)) + '  ' + Rel) < 0 then Exit;
            if Remove and not DeleteFile(Path) then Exit;
          end;
        end;
      until not FindNext(Entry);
    finally
      FindClose(Entry);
    end;
  end;
  Result := True;
end;

function OwnLink(const Path: String): Boolean;
var
  Wsh, Link: Variant;
begin
  Result := False;
  if not FileExists(Path) or IsLink(Path) then Exit;
  try
    Wsh := CreateOleObject('WScript.Shell');
    Link := Wsh.CreateShortcut(Path);
    Result := (CompareText(Link.TargetPath, ExpandConstant('{app}\webapps-shell.exe')) = 0) and
              (CompareText(Link.Arguments, 'open') = 0);
  except
    Result := False;
  end;
end;

function MenuPath: String;
begin
  Result := ExpandConstant('{autoprograms}\WebApps.lnk');
end;

function RecordedPath: String;
var
  Data: AnsiString;
  Name: String;
  I: Integer;
begin
  Result := '';
  if not LoadStringFromFile(ExpandConstant('{app}\start-menu-name'), Data) then Exit;
  Name := Trim(UTF8Decode(Data));
  if (Name = '') or (Length(Name) > 120) then Exit;
  if (Name[1] = '.') or (Name[Length(Name)] = '.') then Exit;
  for I := 1 to Length(Name) do
    if (Ord(Name[I]) < 32) or (Pos(Name[I], '/\:*?"<>|') > 0) then Exit;
  Result := ExpandConstant('{autoprograms}\') + Name + '.lnk';
end;

function NeedShortcut: Boolean;
begin
  Result := not OwnLink(RecordedPath);
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Dir, List: String;
  Receipt: TStringList;
begin
  Dir := ExpandConstant('{app}');
  Result := 'Choose an empty directory or an existing WebApps installation.';
  if IsLink(Dir) or IsLink(Dir + '\webapps-shell.exe') or IsLink(Dir + '\icon.ico') or
     IsLink(Dir + '\start-menu-sha256') or IsLink(Dir + '\start-menu-name') then Exit;
  if not (FileExists(Dir + '\unins000.exe') and FileExists(Dir + '\start-menu-sha256')) and
     (FileExists(Dir + '\webapps-shell.exe') or FileExists(Dir + '\icon.ico') or
      FileExists(Dir + '\start-menu-name') or FileExists(Dir + '\carried-files') or
      FileExists(Dir + '\start-menu-sha256') or DirExists(Dir + '\apps')) then Exit;
  Result := 'Another program already uses the WebApps shortcut.';
  if NeedShortcut and (IsLink(MenuPath) or (FileExists(MenuPath) and not OwnLink(MenuPath))) then Exit;
  Result := 'The apps directory contains unrecognized files. Move them before updating.';
  List := Dir + '\carried-files';
  if IsLink(List) or IsLink(Dir + '\apps') then Exit;
  if DirExists(Dir + '\apps') then begin
    if not FileExists(List) then Exit;
    Receipt := TStringList.Create;
    try
      Receipt.LoadFromFile(List);
      if not CheckCarried(Dir + '\apps', '', Receipt, False) then Exit;
      if not CheckCarried(Dir + '\apps', '', Receipt, True) then Exit;
    finally
      Receipt.Free;
    end;
  end;
  Result := '';
end;

// Never terminate a process by image name. Refuse to remove the running copy.
function InitializeUninstall: Boolean;
var
  ProgramFile: String;
  Handle: TFileStream;
begin
  Result := False;
  ProgramFile := ExpandConstant('{app}\webapps-shell.exe');
  if IsLink(ExpandConstant('{app}')) or IsLink(ExpandConstant('{app}\apps')) or IsLink(ProgramFile) then Exit;
  if FileExists(ProgramFile) then begin
    try
      Handle := TFileStream.Create(ProgramFile, fmOpenReadWrite or fmShareExclusive);
      Handle.Free;
    except
      SuppressibleMsgBox('Quit this copy of WebApps and try again.', mbError, MB_OK, IDOK);
      Exit;
    end;
  end;
  Result := True;
end;

// Pin the bytes of the verified shortcut for renames by the program.
procedure CurStepChanged(CurStep: TSetupStep);
var
  Path: String;
begin
  if CurStep <> ssPostInstall then Exit;
  Path := RecordedPath;
  if not OwnLink(Path) then Path := MenuPath;
  if OwnLink(Path) then
    SaveStringToFile(ExpandConstant('{app}\start-menu-sha256'), GetSHA256OfFile(Path), False);
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Path: String;
begin
  if CurUninstallStep <> usUninstall then Exit;
  Path := RecordedPath;
  if OwnLink(Path) then DeleteFile(Path);
  if OwnLink(MenuPath) then DeleteFile(MenuPath);
end;
