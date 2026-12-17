; WebApps for Windows, or an app's own installer of it: a per-user wizard installer (no administrator needed). Either
; installs WebApps, or updates the WebApps already there (one AppId), and its Start menu entry opens WebApps.
; build.sh compiles it once per architecture:
;   iscc /DArch=x64 /DVersion=0.1.0 /DStage=x64 /DStem=webapps-shell /DFirstArgs=open /DFirstTitle=WebApps webapps-shell.iss
; Stage: the folder with webapps-shell.exe, icon.ico and, for an app, apps\<its id>, which WebApps adds to the apps it
; has as it starts. Stem and FileVersion: the setup's file name (webapps-shell, or the app's id and version). FirstArgs
; and FirstTitle: what the Finished page opens (open, or open -app <its id>), and its name.
; /DDesktop=1 stages the standalone desktop\ runtime and its desktop-files receipt instead of carrying an app.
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
#ifdef Desktop
  #if FirstArgs != "open"
    #error Desktop cannot carry an app
  #endif
  #define Launcher "desktop\WebApps.exe"
  #define OpenArg "--"
#else
  #define Launcher "webapps-shell.exe"
  #define OpenArg "open"
#endif
#if Arch == "arm64"
  #define Allowed "arm64"
#else
  #define Allowed "x64compatible"
#endif

[Setup]
AppId=webapps-shell
; Supersede older uninstall logs that delete file associations unconditionally.
UninstallLogMode=overwrite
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
#ifdef Desktop
; The Chromium payload is large. Keep cross-builds practical under emulation.
Compression=zip/6
#else
Compression=lzma2/max
#endif
SolidCompression=yes
OutputDir=out
OutputBaseFilename={#Stem}-{#FileVersion}-windows-{#Arch}-setup

[Files]
Source: "{#Stage}\webapps-shell.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#Stage}\icon.ico"; DestDir: "{app}"; Flags: ignoreversion
#ifdef Desktop
Source: "{#Stage}\desktop-files"; DestDir: "{app}\.webapps-update\new"; Flags: ignoreversion uninsneveruninstall
Source: "{#Stage}\desktop\*"; DestDir: "{app}\.webapps-update\new\desktop"; Flags: ignoreversion recursesubdirs uninsneveruninstall
#else
; The app it carries, which the program installs when it opens.
Source: "{#Stage}\carried-files"; DestDir: "{app}\.webapps-update\new"; Flags: ignoreversion uninsneveruninstall skipifsourcedoesntexist
Source: "{#Stage}\apps\*"; DestDir: "{app}\.webapps-update\new\apps"; Flags: ignoreversion recursesubdirs uninsneveruninstall skipifsourcedoesntexist
#endif

[Icons]
; Keep the verified shortcut's name when switching between Browser and Desktop.
#ifdef Desktop
Name: "{autoprograms}\{code:ShortcutName}"; Filename: "{app}\{#Launcher}"; WorkingDir: "{app}\desktop"; IconFilename: "{app}\icon.ico"; Flags: uninsneveruninstall; AfterInstall: PinShortcut
#else
Name: "{autoprograms}\{code:ShortcutName}"; Filename: "{app}\{#Launcher}"; Parameters: "open"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Flags: runminimized uninsneveruninstall; AfterInstall: PinShortcut
#endif

[Registry]
; Leave any other application's handlers alone.
Root: HKCU; Subkey: "Software\Classes\.webapp"; ValueType: string; ValueName: ""; ValueData: "WebApps.App"; Check: RegisterExtension
Root: HKCU; Subkey: "Software\Classes\WebApps.App"; ValueType: string; ValueName: ""; ValueData: "WebApps app"; Check: RegisterPackages
Root: HKCU; Subkey: "Software\Classes\WebApps.App\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\icon.ico,0"; Check: RegisterPackages
Root: HKCU; Subkey: "Software\Classes\WebApps.App\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\{#Launcher}"" {#OpenArg} ""%1"""; Check: RegisterPackages
Root: HKCU; Subkey: "Software\Classes\webapps"; ValueType: string; ValueName: ""; ValueData: "URL:WebApps link"; Check: RegisterLinks
Root: HKCU; Subkey: "Software\Classes\webapps"; ValueType: string; ValueName: "URL Protocol"; ValueData: ""; Check: RegisterLinks
Root: HKCU; Subkey: "Software\Classes\webapps\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\icon.ico,0"; Check: RegisterLinks
Root: HKCU; Subkey: "Software\Classes\webapps\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\{#Launcher}"" {#OpenArg} ""%1"""; Check: RegisterLinks

[Run]
#ifdef Desktop
Filename: "{app}\{#Launcher}"; WorkingDir: "{app}\desktop"; Description: "Open WebApps"; Flags: postinstall nowait skipifsilent
#else
Filename: "{app}\webapps-shell.exe"; Parameters: "{#FirstArgs}"; Description: "Open {#FirstTitle}"; Flags: postinstall nowait skipifsilent runminimized
#endif

[UninstallDelete]
Type: files; Name: "{app}\start-menu-name"
Type: files; Name: "{app}\start-menu-sha256"
Type: files; Name: "{app}\.webapps-install"

[Code]
const
  PackageKey = 'Software\Classes\WebApps.App';
  ExtensionKey = 'Software\Classes\.webapp';
  LinkKey = 'Software\Classes\webapps';
  CommandKey = '\shell\open\command';
  BusyMessage = 'Finish any work and close WebApps. If it is still running in the background, restart Windows and try again before opening WebApps.';
var
  SetupComplete, Packages, Links: Boolean;
  Shortcut: String;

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

// Only visit real directories. Every file must match our earlier receipt.
// Consume each receipt entry exactly once. Staging never creates empty directories.
function CheckFiles(const Dir, Prefix: String; Receipt: TStringList; Remove: Boolean): Boolean;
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
            if not CheckFiles(Path, Rel + '/', Receipt, Remove) then Exit;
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

function Payload(const Base, Folder, Manifest: String; Remove: Boolean): Boolean;
var
  Dir, List: String;
  Receipt: TStringList;
  Data: AnsiString;
begin
  Result := False;
  Dir := Base + '\' + Folder;
  List := Base + '\' + Manifest;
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
    if not CheckFiles(Dir, '', Receipt, Remove) or (Receipt.Count <> 0) then Exit;
    if Remove then
      if not (RemoveDir(Dir) and DeleteFile(List)) then Exit;
    Result := True;
  finally
    Receipt.Free;
  end;
end;

function Payloads(const Base: String; Remove: Boolean): Boolean;
begin
  Result := Payload(Base, 'apps', 'carried-files', Remove) and
            Payload(Base, 'desktop', 'desktop-files', Remove);
end;

// The payload and receipt move together via a journal in the installation.
// A restart can finish undoing either rename, even after a partial rollback.
function MovePayload(const FromDir, ToDir, Folder, Manifest: String): Boolean;
var
  Source, Target, List: String;
begin
  Result := False;
  Source := FromDir + '\' + Folder;
  Target := ToDir + '\' + Folder;
  List := FromDir + '\' + Manifest;
  if IsLink(Source) or IsLink(List) then Exit;
  // A move interrupted between the two renames left the receipt at the destination.
  if DirExists(Source) then begin
    if not FileExists(List) and not FileExists(ToDir + '\' + Manifest) then Exit;
    if not RenameFile(Source, Target) then Exit;
  end;
  if FileExists(List) and not RenameFile(List, ToDir + '\' + Manifest) then Exit;
  Result := True;
end;

function MovePayloads(const FromDir, ToDir: String): Boolean;
begin
  Result := MovePayload(FromDir, ToDir, 'apps', 'carried-files') and
            MovePayload(FromDir, ToDir, 'desktop', 'desktop-files');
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
      if not MovePayloads(Dir, Tx + '\new') then Exit;
      if not DeleteFile(Tx + '\publishing') then Exit;
    end;
    if not MovePayloads(Tx + '\old', Dir) then Exit;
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
  if not Payloads(Dir, False) or not Payloads(Tx + '\new', False) then Exit;
#ifdef Desktop
  if not FileExists(Tx + '\new\desktop\WebApps.exe') or
     not FileExists(Tx + '\new\desktop\resources\app\package.json') then Exit;
#endif
  if not MovePayloads(Dir, Tx + '\old') then Exit;
  if not SaveStringToFile(Tx + '\publishing', '1', False) then Exit;
  if not MovePayloads(Tx + '\new', Dir) then Exit;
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
    Result := ((CompareText(Link.TargetPath, ExpandConstant('{app}\webapps-shell.exe')) = 0) and
               (CompareText(Link.Arguments, 'open') = 0)) or
              ((CompareText(Link.TargetPath, ExpandConstant('{app}\desktop\WebApps.exe')) = 0) and
               (CompareText(Link.Arguments, '') = 0));
  except
    Result := False;
  end;
end;

function MenuPath: String;
begin
  Result := ExpandConstant('{autoprograms}\WebApps.lnk');
end;

function ShortcutName(Param: String): String;
begin
  Result := ChangeFileExt(ExtractFileName(Shortcut), '');
end;

// Pin the exact link made by the [Icons] entry for renames by the program.
procedure PinShortcut;
var
  Receipt: String;
begin
  Receipt := ExpandConstant('{app}\start-menu-sha256');
  if IsLink(Receipt) or IsLink(Shortcut) or not FileExists(Shortcut) or
      not SaveStringToFile(Receipt, GetSHA256OfFile(Shortcut), False) then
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

function HasValue(const Key, Name, Expected: String): Boolean;
var
  Value: String;
begin
  Result := RegQueryStringValue(HKCU, Key, Name, Value) and (CompareText(Value, Expected) = 0);
end;

function OwnHandler(const Key: String): Boolean;
begin
  Result := HasValue(Key + CommandKey, '', ExpandConstant('"{app}\webapps-shell.exe" open "%1"')) or
            HasValue(Key + CommandKey, '', ExpandConstant('"{app}\desktop\WebApps.exe" -- "%1"'));
end;

function RegisterPackages: Boolean;
begin
  Result := Packages;
end;

function RegisterExtension: Boolean;
begin
  Result := Packages and (not RegValueExists(HKCU, ExtensionKey, '') or
                         HasValue(ExtensionKey, '', 'WebApps.App'));
end;

function RegisterLinks: Boolean;
begin
  Result := Links;
end;

procedure RemoveHandler(const Key, Title: String);
begin
  if not OwnHandler(Key) then Exit;
  RegDeleteValue(HKCU, Key + CommandKey, '');
  RegDeleteKeyIfEmpty(HKCU, Key + CommandKey);
  RegDeleteKeyIfEmpty(HKCU, Key + '\shell\open');
  RegDeleteKeyIfEmpty(HKCU, Key + '\shell');
  if HasValue(Key + '\DefaultIcon', '', ExpandConstant('{app}\icon.ico,0')) then
    RegDeleteValue(HKCU, Key + '\DefaultIcon', '');
  RegDeleteKeyIfEmpty(HKCU, Key + '\DefaultIcon');
  if HasValue(Key, '', Title) then RegDeleteValue(HKCU, Key, '');
  if (Key = LinkKey) and HasValue(Key, 'URL Protocol', '') then RegDeleteValue(HKCU, Key, 'URL Protocol');
  RegDeleteKeyIfEmpty(HKCU, Key);
  if (Key = PackageKey) and HasValue(ExtensionKey, '', 'WebApps.App') then begin
    RegDeleteValue(HKCU, ExtensionKey, '');
    RegDeleteKeyIfEmpty(HKCU, ExtensionKey);
  end;
end;

// Never terminate a process by image name. Check the installed copies.
function Available(const Path: String): Boolean;
var
  Handle: TFileStream;
begin
  Result := False;
  if IsLink(Path) or DirExists(Path) then Exit;
  if FileExists(Path) then begin
    try
      Handle := TFileStream.Create(Path, fmOpenReadWrite or fmShareExclusive);
      Handle.Free;
    except
      Exit;
    end;
  end;
  Result := True;
end;

function CanReplace(const Dir: String): Boolean;
begin
  Result := Available(Dir + '\webapps-shell.exe') and not IsLink(Dir + '\desktop') and
            Available(Dir + '\desktop\WebApps.exe');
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
      FileExists(Dir + '\desktop-files') or DirExists(Dir + '\desktop') or
      DirExists(Dir + '\.webapps-update')) then Exit;
  Result := 'Another program already uses the WebApps shortcut.';
  Shortcut := RecordedPath;
  if not OwnLink(Shortcut) then Shortcut := MenuPath;
  if IsLink(Shortcut) or DirExists(Shortcut) or (FileExists(Shortcut) and not OwnLink(Shortcut)) then Exit;
  Result := BusyMessage;
  if not CanReplace(Dir) then Exit;
  Result := 'The apps or desktop directory contains unrecognized files. Move them before updating.';
  if not RecoverUpdate(Dir) or not Payloads(Dir, False) then Exit;
  // Decide before any registry writes. An existing handler belongs to us only at this installation path.
  Packages := not RegKeyExists(HKCU, PackageKey) or OwnHandler(PackageKey);
  Links := not RegKeyExists(HKCU, LinkKey) or OwnHandler(LinkKey);
  Result := '';
end;

function InitializeUninstall: Boolean;
var
  Dir: String;
begin
  Result := False;
  Dir := ExpandConstant('{app}');
  if IsLink(Dir) or IsLink(Dir + '\apps') then Exit;
  if not CanReplace(Dir) then begin
    SuppressibleMsgBox(BusyMessage, mbError, MB_OK, IDOK);
    Exit;
  end;
  Result := RecoverUpdate(Dir) and Payloads(Dir, False);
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
    if not OwnLink(Shortcut) then
      RaiseException('Could not verify the Start menu shortcut.');
    if not PublishUpdate(Dir) then RaiseException('Could not update the installed files.');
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
  if not Payloads(ExpandConstant('{app}'), True) then RaiseException('Could not remove the installed files.');
  RemoveHandler(PackageKey, 'WebApps app');
  RemoveHandler(LinkKey, 'URL:WebApps link');
  Path := RecordedPath;
  if OwnLink(Path) then DeleteFile(Path);
  if OwnLink(MenuPath) then DeleteFile(MenuPath);
end;
