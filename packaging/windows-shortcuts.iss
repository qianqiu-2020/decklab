{ Inno remembers the selected tasks, but unchecking desktopicon used to leave
  the old link in place. Identify each launcher by its contents as well as its
  name. Never run a shortcut, its target or a program from the previous install. }
type
  TLauncher = (lkMissing, lkOriginal, lkCustom, lkUnsafe);

function LauncherAttributes(Path: String): LongWord;
  external 'GetFileAttributesW@kernel32.dll stdcall';

function LauncherLongPath(Path, Buffer: String; Capacity: LongWord): LongWord;
  external 'GetLongPathNameW@kernel32.dll stdcall';

{ Setup can retain an 8.3 parent directory while the shell expands it.
  Only expand the known install directory, never a path supplied by a link. }
function ExpandedLauncherRoot(Root: String): String;
var
  Buffer: String;
  Count: LongWord;
begin
  Result := Root;
  if Pos('~', Root) = 0 then Exit;
  SetLength(Buffer, 32768);
  Count := LauncherLongPath(Root, Buffer, Length(Buffer));
  if (Count > 0) and (Count < Length(Buffer)) then
    Result := Copy(Buffer, 1, Count);
end;

function SameLauncherPath(Value, Root, Expanded, Suffix: String): Boolean;
begin
  Result := (CompareText(Value, Root + Suffix) = 0) or
    (CompareText(Value, Expanded + Suffix) = 0);
end;

function SafeLauncherPath(Path: String): Boolean;
var
  Parent: String;
  Attr: LongWord;
begin
  Result := False;
  if (Copy(Path, 2, 2) <> ':\') or (ExpandFileName(Path) <> Path) then Exit;
  Parent := ExtractFileDir(Path);
  if (Length(Path) > 3) and not SafeLauncherPath(Parent) then Exit;
  Attr := LauncherAttributes(Path);
  if Attr = $FFFFFFFF then
    Result := (DLLGetLastError = 2) or (DLLGetLastError = 3)
  else
    Result := (Attr and $400) = 0;  { FILE_ATTRIBUTE_REPARSE_POINT }
end;

function SafeMenuFolder: Boolean;
begin
  Result := SafeLauncherPath(ExpandConstant('{group}'));
end;

function InspectLauncher(Path, Target: String): TLauncher;
var
  Shell, Link: Variant;
  Scratch, Root, Expanded: String;
  Bytes: AnsiString;
  Size: Integer;
  Attr: LongWord;
begin
  Result := lkUnsafe;
  if not SafeLauncherPath(Path) then Exit;
  Attr := LauncherAttributes(Path);
  if Attr = $FFFFFFFF then
  begin
    if (DLLGetLastError = 2) or (DLLGetLastError = 3) then Result := lkMissing;
    Exit;
  end;
  Result := lkCustom;
  if (Attr and $11) <> 0 then Exit;  { read-only or directory }
  if not FileSize(Path, Size) or (Size < 76) or (Size > 1048576) then Exit;
  { WScript can open an empty link for a non-ASCII name on some locales.
    Inspect an identical copy under an ASCII name, without resolving the target. }
  Scratch := ExpandConstant('{tmp}\decklab-inspect.lnk');
  if not CopyFile(Path, Scratch, True) then Exit;
  try
    try
      { LinkFlags at byte offset 20. WScript doesn't expose the Run as
        administrator flag and expands environment-based targets. }
      if not LoadStringFromFile(Scratch, Bytes) or (Length(Bytes) < 76) or
         ((Ord(Bytes[22]) and $22) <> 0) then Exit;
      Root := RemoveBackslashUnlessRoot(ExpandConstant('{app}'));
      Expanded := ExpandedLauncherRoot(Root);
      Shell := CreateOleObject('WScript.Shell');
      Link := Shell.CreateShortcut(Scratch);
      if SameLauncherPath(Link.TargetPath, AddBackslash(Root), AddBackslash(Expanded), Target) and
         SameLauncherPath(Link.WorkingDirectory, Root, Expanded, '') and
         SameLauncherPath(Link.IconLocation, AddBackslash(Root), AddBackslash(Expanded), '{#AppIcon},0') and
         (Link.Arguments = '') and (Link.Description = '') and (Link.Hotkey = '') and
         (Link.WindowStyle = 1) then Result := lkOriginal;
    except
      Log('Keeping unrecognized shortcut: ' + Path);
    end;
  finally
    DeleteFile(Scratch);
  end;
end;

function InstallMenuLauncher: Boolean;
begin
  Result := InspectLauncher(ExpandConstant('{group}\DeckLab.lnk'),
    'Start-decklab-LAN.cmd') in [lkMissing, lkOriginal];
end;

function InstallDesktopLauncher: Boolean;
var
  Kind: TLauncher;
begin
  Kind := InspectLauncher(ExpandConstant('{userdesktop}\DeckLab.lnk'), 'Start-decklab-LAN.cmd');
  Result := (Kind = lkOriginal) or ((Kind = lkMissing) and WizardIsTaskSelected('desktopicon'));
end;

{ Older uninstall logs remember paths, even after a user customizes a link.
  Keep customized files open without delete sharing while Inno replays them.
  No renames, side files or changes to permissions are needed. }
var
  ProtectedLinks: array of TFileStream;

procedure CheckLauncher(Path, Target: String; Uninstalling: Boolean);
var
  Kind: TLauncher;
  I: Integer;
begin
  Kind := InspectLauncher(Path, Target);
  if Uninstalling and (Kind = lkCustom) then
  begin
    I := GetArrayLength(ProtectedLinks);
    SetArrayLength(ProtectedLinks, I + 1);
    try
      ProtectedLinks[I] := TFileStream.Create(Path, fmOpenRead or fmShareDenyNone);
    except
      Log('Could not protect custom shortcut: ' + Path);
    end;
  end
  else if not Uninstalling and (Kind = lkOriginal) then
    if not DeleteFile(Path) then Log('Could not remove old shortcut: ' + Path);
end;

procedure CheckMenu(Dir: String; Uninstalling: Boolean);
var
  Prefix: String;
begin
  if not SafeLauncherPath(Dir) or not DirExists(Dir) then Exit;
  Prefix := AddBackslash(Dir) + 'DeckLab - ';
  CheckLauncher(Prefix + '本机访问.lnk', 'Start-decklab.cmd', Uninstalling);
  CheckLauncher(Prefix + '局域网有密码.lnk', 'Start-decklab-LAN.cmd', Uninstalling);
  CheckLauncher(Prefix + '局域网无密码.lnk', 'Start-decklab-LAN-Open.cmd', Uninstalling);
  if Uninstalling then
    CheckLauncher(AddBackslash(Dir) + 'DeckLab.lnk', 'decklab-tray.exe', True);
end;

procedure CheckMenus(Uninstalling: Boolean);
var
  Programs, Group: String;
begin
  { The same AppId has had several default groups. A registered upgrade
    can still use the original group after the product was renamed. }
  Programs := ExpandConstant('{userprograms}\');
  Group := ExpandConstant('{group}');
  CheckMenu(Programs + 'DeckLab', Uninstalling);
  CheckMenu(Programs + 'seriald', Uninstalling);
  if (CompareText(Group, Programs + 'DeckLab') <> 0) and
     (CompareText(Group, Programs + 'seriald') <> 0) then CheckMenu(Group, Uninstalling);
end;

procedure RemoveLegacyLaunchers;
begin
  { Only discard the mode-specific entries once the replacement is present. }
  if InspectLauncher(ExpandConstant('{group}\DeckLab.lnk'), 'decklab-tray.exe') = lkOriginal then
    CheckMenus(False);
end;

procedure ProtectCustomLaunchers;
begin
  CheckLauncher(ExpandConstant('{userdesktop}\DeckLab.lnk'), 'decklab-tray.exe', True);
  CheckMenus(True);
end;

procedure ReleaseCustomLaunchers;
var
  I: Integer;
begin
  for I := 0 to GetArrayLength(ProtectedLinks) - 1 do
    if ProtectedLinks[I] <> nil then ProtectedLinks[I].Free;
end;
