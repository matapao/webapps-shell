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
CloseApplications=no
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
Source: "{#Stage}\carried-files"; DestDir: "{app}\.webapps-update\new"; Flags: ignoreversion uninsneveruninstall skipifsourcedoesntexist
Source: "{#Stage}\apps\*"; DestDir: "{app}\.webapps-update\new\apps"; Flags: ignoreversion recursesubdirs uninsneveruninstall skipifsourcedoesntexist

[Icons]
; The shortcut runs "webapps-shell.exe open": start WebApps if it isn't running, then open it in the browser. Its
; console window starts minimized, since it only waits for WebApps to answer.
Name: "{autoprograms}\{#Title}"; Filename: "{app}\webapps-shell.exe"; Parameters: "open"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Flags: runminimized uninsneveruninstall; Check: NeedShortcut; AfterInstall: PinShortcut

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
Type: files; Name: "{app}\.webapps-install"

[Code]
var
  SetupComplete: Boolean;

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
// Consume each receipt entry exactly once. Staging never creates empty directories.
function CheckCarried(const Dir, Prefix: String; Receipt: TStringList; Remove: Boolean): Boolean;
var
  Entry: TFindRec;
  Path, Rel: String;
  Before, Index: Integer;
begin
  Result := False;
  Before := Receipt.Count;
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
            if Remove then
              if not RemoveDir(Path) then Exit;
          end else begin
            Index := Receipt.IndexOf(Lowercase(GetSHA256OfFile(Path)) + '  ' + Rel);
            if Index < 0 then Exit;
            Receipt.Delete(Index);
            if Remove then
              if not DeleteFile(Path) then Exit;
          end;
        end;
      until not FindNext(Entry);
    finally
      FindClose(Entry);
    end;
  end;
  Result := Receipt.Count < Before;
end;

function Carried(const Base: String; Remove: Boolean): Boolean;
var
  Dir, List: String;
  Receipt: TStringList;
  Data: AnsiString;
begin
  Result := False;
  Dir := Base + '\apps';
  List := Base + '\carried-files';
  if IsLink(Dir) or IsLink(List) or FileExists(Dir) or DirExists(List) then Exit;
  if not DirExists(Dir) then begin
    Result := not FileExists(List);
    Exit;
  end;
  if not FileExists(List) then Exit;
  Receipt := TStringList.Create;
  try
    if not LoadStringFromFile(List, Data) then Exit;
    Receipt.Text := UTF8Decode(Data);
    if not CheckCarried(Dir, '', Receipt, Remove) or (Receipt.Count <> 0) then Exit;
    if Remove then
      if not (RemoveDir(Dir) and DeleteFile(List)) then Exit;
    Result := True;
  finally
    Receipt.Free;
  end;
end;

// The payload and receipt move together via a journal in the installation.
// A restart can finish undoing either rename, even after a partial rollback.
function MoveCarried(const FromDir, ToDir: String): Boolean;
begin
  Result := False;
  if IsLink(FromDir + '\apps') or IsLink(FromDir + '\carried-files') then Exit;
  if DirExists(FromDir + '\apps') and not RenameFile(FromDir + '\apps', ToDir + '\apps') then Exit;
  if FileExists(FromDir + '\carried-files') and
      not RenameFile(FromDir + '\carried-files', ToDir + '\carried-files') then Exit;
  Result := True;
end;

function RecoverUpdate(const Dir: String): Boolean;
var
  Tx: String;
  Marker: AnsiString;
begin
  Result := False;
  Tx := Dir + '\.webapps-update';
  if IsLink(Tx) or FileExists(Tx) then Exit;
  if not DirExists(Tx) then begin
    Result := True;
    Exit;
  end;
  if IsLink(Tx + '\new') or IsLink(Tx + '\old') or IsLink(Tx + '\path') then Exit;
  // A stop immediately before writing or after removing the path can only
  // leave an empty journal. RemoveDir refuses a non-empty directory.
  if not FileExists(Tx + '\path') then begin
    Result := RemoveDir(Tx);
    Exit;
  end;
  if not LoadStringFromFile(Tx + '\path', Marker) or (UTF8Decode(Marker) <> Dir) then Exit;
  if not FileExists(Tx + '\committed') then begin
    if FileExists(Tx + '\publishing') then begin
      if not MoveCarried(Dir, Tx + '\new') then Exit;
      if not DeleteFile(Tx + '\publishing') then Exit;
    end;
    if not MoveCarried(Tx + '\old', Dir) then Exit;
  end;
  // Keep the commit marker until the old payload is gone. A restart while
  // cleaning up must never restore a partially deleted previous version.
  if DirExists(Tx + '\old') and not DelTree(Tx + '\old', True, True, True) then Exit;
  if DirExists(Tx + '\new') and not DelTree(Tx + '\new', True, True, True) then Exit;
  if FileExists(Tx + '\committed') and not DeleteFile(Tx + '\committed') then Exit;
  Result := DeleteFile(Tx + '\path') and RemoveDir(Tx);
end;

function PublishUpdate(const Dir: String): Boolean;
var
  Tx: String;
begin
  Result := False;
  Tx := Dir + '\.webapps-update';
  if not Carried(Dir, False) or not Carried(Tx + '\new', False) then Exit;
  if not MoveCarried(Dir, Tx + '\old') then Exit;
  if not SaveStringToFile(Tx + '\publishing', '1', False) then Exit;
  if not MoveCarried(Tx + '\new', Dir) then Exit;
  Result := RenameFile(Tx + '\publishing', Tx + '\committed');
end;

function OwnLink(const Path: String): Boolean;
var
  Receipt: String;
  Hash: AnsiString;
  Wsh, Link: Variant;
begin
  Result := False;
  if not FileExists(Path) or IsLink(Path) then Exit;
  Receipt := ExpandConstant('{app}\start-menu-sha256');
  if IsLink(Receipt) then Exit;
  if FileExists(Receipt) then begin
    Result := LoadStringFromFile(Receipt, Hash) and
              (CompareText(UTF8Decode(Hash), GetSHA256OfFile(Path)) = 0);
    Exit;
  end;
  // An interrupted setup can have made the link without recording its hash.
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

// Pin the exact link made by the [Icons] entry for renames by the program.
procedure PinShortcut;
var
  Receipt: String;
begin
  Receipt := ExpandConstant('{app}\start-menu-sha256');
  if IsLink(Receipt) or IsLink(MenuPath) or not FileExists(MenuPath) or
      not SaveStringToFile(Receipt, GetSHA256OfFile(MenuPath), False) then
    RaiseException('Could not record the Start menu shortcut.');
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
  Dir, Receipt: String;
  Marker: AnsiString;
begin
  Dir := ExpandConstant('{app}');
  Receipt := Dir + '\.webapps-install';
  Result := 'Choose an empty directory or an existing WebApps installation.';
  if IsLink(Dir) or IsLink(Dir + '\webapps-shell.exe') or IsLink(Dir + '\icon.ico') or
     IsLink(Dir + '\unins000.exe') or IsLink(Dir + '\start-menu-sha256') or
     IsLink(Dir + '\start-menu-name') or IsLink(Receipt) or DirExists(Receipt) then Exit;
  // New versions record the root before installing any files. Older versions
  // only left the uninstaller and a verified shortcut receipt.
  if FileExists(Receipt) then begin
    if not LoadStringFromFile(Receipt, Marker) or (UTF8Decode(Marker) <> Dir) then Exit;
  end else if not (FileExists(Dir + '\unins000.exe') and FileExists(Dir + '\start-menu-sha256')) and
     (FileExists(Dir + '\webapps-shell.exe') or FileExists(Dir + '\icon.ico') or
      FileExists(Dir + '\start-menu-name') or FileExists(Dir + '\carried-files') or
      FileExists(Dir + '\start-menu-sha256') or DirExists(Dir + '\apps') or
      DirExists(Dir + '\.webapps-update')) then Exit;
  Result := 'Another program already uses the WebApps shortcut.';
  if NeedShortcut and (IsLink(MenuPath) or (FileExists(MenuPath) and not OwnLink(MenuPath))) then Exit;
  Result := 'The apps directory contains unrecognized files. Move them before updating.';
  if not RecoverUpdate(Dir) or not Carried(Dir, False) then Exit;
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
  if not RecoverUpdate(ExpandConstant('{app}')) or not Carried(ExpandConstant('{app}'), False) then Exit;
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

procedure CurStepChanged(CurStep: TSetupStep);
var
  Path, Dir, Tx: String;
begin
  if (CurStep <> ssInstall) and (CurStep <> ssPostInstall) then Exit;
  Dir := ExpandConstant('{app}');
  Tx := Dir + '\.webapps-update';
  if CurStep = ssInstall then begin
    Path := Dir + '\.webapps-install';
    if not ForceDirectories(Dir) or IsLink(Path) or
        (not FileExists(Path) and not SaveStringToFile(Path, UTF8Encode(Dir), False)) then
      RaiseException('Could not record the installation folder.');
    if DirExists(Tx) or IsLink(Tx) or not CreateDir(Tx) or
        not SaveStringToFile(Tx + '\path', UTF8Encode(Dir), False) or
        not CreateDir(Tx + '\new') or not CreateDir(Tx + '\old') then
      RaiseException('Could not prepare the app update.');
    Exit;
  end;
  try
    if not OwnLink(RecordedPath) and not OwnLink(MenuPath) then
      RaiseException('Could not verify the Start menu shortcut.');
    if not PublishUpdate(Dir) then RaiseException('Could not install the carried app.');
  finally
    if not RecoverUpdate(Dir) then RaiseException('Run the installer again to recover the previous app.');
  end;
  SetupComplete := True;
end;

// Inno otherwise reports success even when ssPostInstall raises an exception.
function GetCustomSetupExitCode: Integer;
begin
  if SetupComplete then Result := 0 else Result := 10;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Path: String;
begin
  if CurUninstallStep <> usUninstall then Exit;
  if not Carried(ExpandConstant('{app}'), True) then RaiseException('Could not remove the carried app.');
  Path := RecordedPath;
  if OwnLink(Path) then DeleteFile(Path);
  if OwnLink(MenuPath) then DeleteFile(MenuPath);
end;
