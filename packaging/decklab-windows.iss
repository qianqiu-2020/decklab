; Compile with tools/build_windows_installer.ps1 after staging the application bundle.
#ifndef AppVersion
  #error "AppVersion must be supplied by the builder"
#endif
#ifndef ArtifactBase
  #define ArtifactBase "decklab-" + AppVersion + "-windows-x64-setup"
#endif
#ifndef ReleaseEdition
  #error "ReleaseEdition must be supplied by the builder"
#endif
#ifndef BundleDir
  #error "BundleDir must be supplied by the builder"
#endif
#ifndef OutputDir
  #error "OutputDir must be supplied by the builder"
#endif

#ifndef AppIcon
  #error "AppIcon must be supplied by the builder"
#endif
#if FileExists(BundleDir + "\_internal\station-root-ca.cer")
  #if ReleaseEdition != "internal"
    #error "The community installer cannot contain a private CA"
  #endif
  #define StationRootDigest GetSHA256OfFile(BundleDir + "\_internal\station-root-ca.cer")
#elif ReleaseEdition == "internal"
  #error "Internal installers require an approved station root CA"
#endif
#if FileExists(BundleDir + "\_internal\station-defaults.json")
  #define PrivateStation
#endif
#if FileExists(BundleDir + "\_internal\fleet-center.json")
  #define FleetAdminDigest GetSHA256OfFile(BundleDir + "\decklab.exe")
  #define FleetConfigDigest GetSHA256OfFile(BundleDir + "\_internal\fleet-center.json")
#endif
#if FileExists(BundleDir + "\_internal\station-docker-installer.txt")
  #define StationDockerInstaller
#endif
#if FileExists(BundleDir + "\titanx\edge.exe")
  #define BundledTitanX
#endif
#if FileExists(BundleDir + "\_internal\decklab-flash.exe")
  #define RetainsTitanX "True"
#else
  #define RetainsTitanX "False"
#endif
#if !FileExists(BundleDir + "\decklab-tray.exe") || !FileExists(BundleDir + "\_internal\mcp-catalog.json") || !FileExists(BundleDir + "\_internal\terminal-worker\decklab-terminal-worker.exe")
  #error "Build the native DeckLab station, tray launcher and terminal worker before compiling Setup"
#endif

#ifndef RetirementTransactionSource
  #define RetirementTransactionSource "windows-upgrade-transaction.ps1"
#endif
#ifndef RetirementScopeSource
  #define RetirementScopeSource "windows-retirement-scope.json"
#endif
#define RetirementManifest GetSHA256OfFile(BundleDir + "\bundle-manifest.json")

[Setup]
AppId={{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}
AppName=DeckLab
SetupMutex=Global\DeckLabRetirementTxn-51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA
AppVersion={#AppVersion}
AppPublisher=decklab contributors
DefaultDirName={code:DefaultInstallDir}
DefaultGroupName=DeckLab
UsePreviousAppDir=yes
UsePreviousTasks=yes
DisableDirPage=no
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
OutputDir={#OutputDir}
OutputBaseFilename={#ArtifactBase}
#ifdef LocalFast
Compression=zip/1
SolidCompression=no
#else
; Keep both compressors busy even on the smaller station profile.
Compression=lzma2/ultra
LZMANumBlockThreads=2
LZMABlockSize=65536
SolidCompression=yes
#endif
WizardStyle=modern
CloseApplications=yes
; The registry and MCP workers exit with their host. Restart Manager must
; close the host first instead of trying to shut down its headless workers.
CloseApplicationsFilterExcludes=decklab-mcp-gateway.exe
RestartApplications=no
SetupIconFile=decklab.ico
UninstallDisplayIcon={app}\{#AppIcon}

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"
Name: "chinesesimplified"; MessagesFile: "inno-languages\ChineseSimplified.isl"

[Messages]
english.FinishedLabel=[name] is installed.%n%nSharing this workstation? If Windows Firewall prompts for decklab.exe, allow it only on a trusted private or domain network. For local use only, no access is needed.
english.FinishedLabelNoIcons=[name] is installed.%n%nSharing this workstation? If Windows Firewall prompts for decklab.exe, allow it only on a trusted private or domain network. For local use only, no access is needed.
chinesesimplified.FinishedLabel=[name] 已安装。%n%n要让其他电脑访问吗？如 Windows 防火墙提示，请仅在可信的专用或域网络上允许 decklab.exe。只在本机使用无需放行。
chinesesimplified.FinishedLabelNoIcons=[name] 已安装。%n%n要让其他电脑访问吗？如 Windows 防火墙提示，请仅在可信的专用或域网络上允许 decklab.exe。只在本机使用无需放行。

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateShortcut}"; Flags: unchecked
Name: "autostart"; Description: "{cm:StartOnSignIn}"; Flags: unchecked
#if FileExists(BundleDir + "\usb-driver\spacemit_usb.inf")
Name: "usbdriver"; Description: "{cm:FlashDriverTask}"; Check: UsbDriverNeeded; Flags: unchecked checkedonce
#endif

[Files]
Source: "{#RetirementTransactionSource}"; Flags: dontcopy
Source: "windows-transaction-file.cs"; Flags: dontcopy
Source: "{#RetirementScopeSource}"; Flags: dontcopy
#ifdef StationRootDigest
Source: "windows-station-ca.ps1"; Flags: dontcopy
#endif
Source: "windows-install-edition.ps1"; Flags: dontcopy
Source: "windows-upgrade-mode.ps1"; Flags: dontcopy
Source: "windows-process-launch.cs"; Flags: dontcopy
Source: "{#BundleDir}\bundle-manifest.json"; DestDir: "{app}"; Flags: ignoreversion
#if FileExists(BundleDir + "\usb-driver\spacemit_usb.inf")
Source: "{#BundleDir}\Install-decklab-USB-Driver.ps1"; Flags: dontcopy
#endif
Source: "{#BundleDir}\*"; DestDir: "{app}"; Excludes: "data\*,\bundle-manifest.json"; Flags: ignoreversion recursesubdirs createallsubdirs

[InstallDelete]
Type: files; Name: "{userstartup}\DeckLab Tray.lnk"; Tasks: not autostart; Check: InstalledStartupLink
#ifdef BundledTitanX
Type: files; Name: "{app}\titanx\component-manifest.json"
#endif
; Register the previous host with Restart Manager and remove renamed launchers.
Type: files; Name: "{app}\seriald.exe"
Type: files; Name: "{app}\seriald.exe.sha256"
Type: files; Name: "{app}\Start-seriald.cmd"
Type: files; Name: "{app}\Start-seriald-Web.cmd"
Type: files; Name: "{app}\Start-seriald-Backend.cmd"
Type: files; Name: "{app}\Start-seriald-LAN.cmd"
Type: files; Name: "{app}\Start-seriald-LAN.ps1"
Type: files; Name: "{app}\Start-seriald-LAN-Open.cmd"
Type: files; Name: "{app}\Start-seriald-LAN-Open.ps1"
Type: files; Name: "{app}\Install-seriald-USB-Driver.cmd"
Type: files; Name: "{app}\Install-seriald-USB-Driver.ps1"
Type: files; Name: "{app}\Get-seriald-LANFirewall.ps1"
Type: files; Name: "{app}\serialctl.cmd"
Type: files; Name: "{app}\seriald-admin.cmd"

Type: files; Name: "{app}\lan-firewall.json"
Type: files; Name: "{app}\_internal\station-defaults.json"
Type: files; Name: "{app}\_internal\fleet-center.json"
Type: files; Name: "{app}\_internal\update-channel.json"
Type: files; Name: "{app}\_internal\update-nexus-ca.pem"
Type: files; Name: "{app}\_internal\station-docker-installer.txt"

[UninstallDelete]
Type: filesandordirs; Name: "{app}\desktop-component"
Type: files; Name: "{app}\titanx\component-manifest.json"

[Dirs]
; Runtime data belongs to the user: upgrades and uninstall leave it intact.
Name: "{app}\data"; Flags: uninsneveruninstall

[Icons]
Name: "{group}\DeckLab"; Filename: "{app}\decklab-tray.exe"; WorkingDir: "{app}"; IconFilename: "{app}\{#AppIcon}"; Check: InstallMenuLauncher
#if FileExists(BundleDir + "\usb-driver\spacemit_usb.inf")
Name: "{group}\DeckLab - 安装 USB 刷机驱动"; Filename: "{app}\Install-decklab-USB-Driver.cmd"; WorkingDir: "{app}"; IconFilename: "{app}\{#AppIcon}"; Check: SafeMenuFolder
#endif
Name: "{group}\卸载 DeckLab"; Filename: "{uninstallexe}"; Check: SafeMenuFolder
Name: "{userdesktop}\DeckLab"; Filename: "{app}\decklab-tray.exe"; WorkingDir: "{app}"; IconFilename: "{app}\{#AppIcon}"; Check: InstallDesktopLauncher
Name: "{userstartup}\DeckLab Tray"; Filename: "{app}\decklab-tray.exe"; Parameters: "--no-browser"; WorkingDir: "{app}"; IconFilename: "{app}\{#AppIcon}"; Tasks: autostart

[CustomMessages]
english.FreshDirectoryError=Could not create a private installation folder. Check the selected drive or choose another folder.
chinesesimplified.FreshDirectoryError=无法创建当前用户专用的安装目录。请检查所选磁盘，或选择其他目录。
english.EditionMismatch=The installed DeckLab edition conflicts with this installer or cannot be identified. Use the original release channel and restore its installation metadata.
chinesesimplified.EditionMismatch=此安装包与现有 DeckLab 的发行渠道不符，或无法识别原渠道。请核对原安装渠道和安装清单后重试。
english.TitanXMissing=To keep the installed TitanX worker, use the internal installer and keep the existing installation directory.
chinesesimplified.TitanXMissing=请使用内部版安装器并保留原安装目录，才能继续使用已安装的 TitanX。
english.CreateShortcut=Create a desktop shortcut
chinesesimplified.CreateShortcut=创建桌面快捷方式
english.StartOnSignIn=Start DeckLab in the system tray when I sign in to Windows (no browser)
chinesesimplified.StartOnSignIn=我登录 Windows 时在系统托盘启动 DeckLab（不打开浏览器）
english.FlashDriverTask=Install the USB driver for flashing boards (optional, may need administrator approval). Skip for serial logs.
chinesesimplified.FlashDriverTask=安装 USB 刷机驱动（可选，可能需要管理员确认）。只看串口日志可跳过。
english.LaunchProtectedLAN=Start DeckLab in the tray and open the browser to set a password or sign in
chinesesimplified.LaunchProtectedLAN=启动 DeckLab 托盘，在浏览器中设置密码或登录
english.CloseOtherSession=DeckLab is running from this directory in another Windows session. Stop DeckLab in that session and run Setup again.
chinesesimplified.CloseOtherSession=另一个 Windows 登录会话正在从此目录运行 DeckLab。请在原会话停止 DeckLab，再运行安装器。
english.UnknownUpdateLauncher=Setup could not identify how to restart the current DeckLab. Open DeckLab from its Start menu shortcut and retry.
chinesesimplified.UnknownUpdateLauncher=无法识别当前 DeckLab 的启动方式。请通过开始菜单的 DeckLab 快捷方式启动后再更新。
english.ResumeFailed=Setup could not restart DeckLab. Check that it is stopped, then start it from the installation folder.
chinesesimplified.ResumeFailed=安装程序未能重新启动 DeckLab。请确认工位已停止，再从安装目录启动。
english.StoppedStationDirectory=Setup already stopped DeckLab. Keep the original installation folder or cancel Setup to restart the previous workstation.
chinesesimplified.StoppedStationDirectory=安装器已停止原工位。请保留原安装目录，或取消安装以重新启动原工位。
english.StationStillRunning=DeckLab could not confirm that the workstation and its workers stopped. Check running tasks and board ownership before retrying.
chinesesimplified.StationStillRunning=安装器未确认工位和后台程序都已停止。请检查在途任务和板卡占用后再试。
#ifdef FleetAdminDigest
english.LeaveCenterOnRemoval=Leave the center and release the automatically registered station name and domain?%n%nChoose Yes if you plan to reinstall from scratch. Close DeckLab first. Choose No to keep the registration with your existing data. Uninstall keeps your files either way.
chinesesimplified.LeaveCenterOnRemoval=退出中心并释放自动登记的工位名和域名吗？%n%n全新重装请选择「是」，请先关闭 DeckLab。若要保留原登记并继续用原数据，请选「否」。卸载都会保留数据文件。
english.CenterReleaseUnknown=The center release could not be confirmed. Keep your data directory. Reinstall with the original account and data, then choose System settings → Resource sharing → Leave center when online. If you lost the data, contact the center administrator.
chinesesimplified.CenterReleaseUnknown=未确认退出中心。请保留原数据目录。用原账户和原数据重装后，联网在「系统配置 → 资源共享」点「退出中心」。数据已丢失时请联系中心管理员。
english.CenterDomainPending=The station left the center. Immediate domain release was not confirmed. Use the HTTPS IP address after reinstalling until the domain becomes available. You do not need to leave the center again.
chinesesimplified.CenterDomainPending=已退出中心，域名尚未确认即时释放。重装后可先用 HTTPS IP 地址，无需重复退出。
#endif
#ifdef StationRootDigest
english.StationTrustPending=DeckLab is installed. Windows has not confirmed the organization HTTPS certificate. Use the local address or contact IT.
chinesesimplified.StationTrustPending=DeckLab 已安装。Windows 未确认组织的 HTTPS 根证书。请先使用本机地址，或联系 IT 核对证书。
#endif
english.UsbDriverSkipped=DeckLab is installed. Before flashing, use the Start menu to install the USB driver or ask your administrator to provide it.
chinesesimplified.UsbDriverSkipped=DeckLab 已安装。刷机前可从开始菜单安装 USB 驱动，或联系管理员统一安装。
#ifdef StationDockerInstaller
english.InstallContainerRuntime=Install the company runtime for container-based tasks (optional)
chinesesimplified.InstallContainerRuntime=为需要容器的任务安装公司容器组件（可选）
#else
english.InstallContainerRuntime=Install Rancher Desktop for container-based test cases (optional)
chinesesimplified.InstallContainerRuntime=为需要容器的用例安装 Rancher Desktop（可选）
#endif

[Run]
#ifdef StationDockerInstaller
Filename: "{sys}\cmd.exe"; Parameters: "{code:DockerInstallerCommand}"; WorkingDir: "{app}"; Description: "{cm:InstallContainerRuntime}"; Flags: postinstall unchecked skipifsilent runasoriginaluser
#else
Filename: "{code:WingetPath}"; Parameters: "install --id SUSE.RancherDesktop --exact --source winget --interactive"; Description: "{cm:InstallContainerRuntime}"; Check: CanInstallRancherDesktop; Flags: postinstall unchecked skipifsilent runasoriginaluser
#endif
Filename: "{app}\decklab-tray.exe"; WorkingDir: "{app}"; Description: "{cm:LaunchProtectedLAN}"; Check: OfferDefaultStart; Flags: postinstall nowait skipifsilent runasoriginaluser
Filename: "{app}\decklab-tray.exe"; WorkingDir: "{app}"; Description: "{cm:LaunchProtectedLAN}"; Check: OfferManualStart; Flags: postinstall unchecked nowait skipifsilent runasoriginaluser

[Code]
var
  PreviousMode, PreviousPort, RetirementExitCode: Integer;
  RetirementRoot, PreviousDir: String;
  RetirementToolsReady, NativeInstallStarted, NativeInstallDone, RetirementAccepted, PreviousSplit, PreviousTray: Boolean;
  PreserveTitanX, ExistingInstall: Boolean;
  SuggestedFreshDir, CreatedFreshDir: String;

function IsAutomaticUpdate: Boolean;
begin
  Result := ExpandConstant('{param:DECKLABUPDATE|0}') = '1';
end;

#include "windows-shortcuts.iss"

#ifdef FleetAdminDigest
{ Setup runs per-user. Never launch an installed program with an elevated
  uninstaller token, or after an unverified replacement of the program or CA. }
function ElevatedUninstallToken: Integer;
  external 'IsUserAnAdmin@shell32.dll stdcall';

function UninstallOverride(Setting: String): Boolean;
begin
  Result := (GetEnv('DECKLAB_' + Setting) <> '') or (GetEnv('SERIALD_' + Setting) <> '');
end;

function LeaveCenterOnRemoval: Integer;
var
  Dir, ProgramFile: String;
  Code: Integer;
begin
  Result := -1;
  Dir := ExpandConstant('{app}');
  ProgramFile := AddBackslash(Dir) + 'decklab.exe';
  if (ElevatedUninstallToken <> 0) or UninstallOverride('BASE') or UninstallOverride('STATIC') or
     UninstallOverride('FLEET_CENTER_URL') or UninstallOverride('FLEET_CENTER_CA') then Exit;
  try
    if (CompareText(GetSHA256OfFile(ProgramFile), '{#FleetAdminDigest}') <> 0) or
       (CompareText(GetSHA256OfFile(AddBackslash(Dir) + '_internal\fleet-center.json'),
         '{#FleetConfigDigest}') <> 0) then Exit;
    if Exec(ProgramFile, 'admin --base "' + AddBackslash(Dir) + 'data" leave-center --apply --uninstall',
      Dir, SW_HIDE, ewWaitUntilTerminated, Code) then Result := Code;
  except
    Result := -1;
  end;
end;

#endif

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Notice: String;
begin
  if CurUninstallStep = usUninstall then ProtectCustomLaunchers;
  if CurUninstallStep = usPostUninstall then ReleaseCustomLaunchers;
#ifdef FleetAdminDigest
  { Only after the user has confirmed an actual uninstall, before deleting
    the executable. Setup, updates and a cancelled uninstall cannot run this. }
  if (CurUninstallStep <> usUninstall) or IsAutomaticUpdate or
     (ExpandConstant('{param:KEEPREGISTRATION|0}') <> '0') then Exit;
  if not FileExists(ExpandConstant('{app}\data\fleet-node.sqlite3')) and
     not FileExists(ExpandConstant('{app}\data\web-settings.json')) then Exit;
  if not UninstallSilent then
    if MsgBox(ExpandConstant('{cm:LeaveCenterOnRemoval}'), mbConfirmation, MB_YESNO) <> IDYES then Exit;
  case LeaveCenterOnRemoval of
    0: Exit;
    3: Notice := ExpandConstant('{cm:CenterDomainPending}');
  else
    Notice := ExpandConstant('{cm:CenterReleaseUnknown}');
  end;
  Log(Notice);
  if not UninstallSilent then MsgBox(Notice, mbInformation, MB_OK);
#endif
end;

function InstalledStartupLink: Boolean;
begin
  Result := GetPreviousData('StartupLink', '') = '1';
end;

procedure RegisterPreviousData(PreviousDataKey: Integer);
begin
  SetPreviousData(PreviousDataKey, 'ReleaseEdition', '{#ReleaseEdition}');
  if WizardIsTaskSelected('autostart') then SetPreviousData(PreviousDataKey, 'StartupLink', '1')
  else SetPreviousData(PreviousDataKey, 'StartupLink', '0');
end;

function EditionMatches(Dir: String): Boolean;
var
  Code: Integer;
begin
  Result := True;
  if not (FileExists(AddBackslash(Dir) + 'decklab.exe') or
          FileExists(AddBackslash(Dir) + 'seriald.exe') or
          FileExists(AddBackslash(Dir) + '_internal\release-edition.txt')) then Exit;
  ExtractTemporaryFile('windows-install-edition.ps1');
  Result := Exec(ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
    ExpandConstant('{tmp}\windows-install-edition.ps1') + '" -InstallDir "' +
    RemoveBackslashUnlessRoot(Dir) + '" -Edition {#ReleaseEdition}',
    ExpandConstant('{tmp}'), SW_HIDE, ewWaitUntilTerminated, Code) and (Code = 0);
end;

#ifndef BundledTitanX
function HasTitanX(Dir: String): Boolean;
begin
  Result := (Dir <> '') and
    (FileExists(AddBackslash(Dir) + 'titanx\edge.exe') or
     FileExists(AddBackslash(Dir) + 'titanx-component\edge.exe'));
end;
#endif

function InspectStation(Dir, Options: String; var Code: Integer): Boolean;
begin
  Result := Exec(ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
    ExpandConstant('{tmp}\windows-upgrade-mode.ps1') + '" -InstallDir "' +
    RemoveBackslashUnlessRoot(Dir) + '"' + Options,
    ExpandConstant('{tmp}'), SW_HIDE, ewWaitUntilTerminated, Code);
end;

function PrepareExistingInstall(Dir: String): String;
var
  Code: Integer;
  Edition, OldDir: String;
  HasStation: Boolean;
begin
  Result := '';
  Edition := GetPreviousData('ReleaseEdition', '');
  if ((Edition <> '') and (Edition <> '{#ReleaseEdition}')) or
      not EditionMatches(Dir) then
  begin
    Result := ExpandConstant('{cm:EditionMismatch}');
    Exit;
  end;
  if RegQueryStringValue(HKA,
    'Software\Microsoft\Windows\CurrentVersion\Uninstall\{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}_is1',
    'InstallLocation', OldDir) and (OldDir <> '') and
    (CompareText(RemoveBackslashUnlessRoot(OldDir), Dir) <> 0) then
    if not EditionMatches(OldDir) then
    begin
      Result := ExpandConstant('{cm:EditionMismatch}');
      Exit;
    end;
#ifndef BundledTitanX
  PreserveTitanX := HasTitanX(Dir);
  if (HasTitanX(OldDir) and
      (CompareText(RemoveBackslashUnlessRoot(OldDir), Dir) <> 0)) or
      (PreserveTitanX and (not {#RetainsTitanX} or ('{#ReleaseEdition}' <> 'internal') or
      not FileExists(AddBackslash(Dir) + 'bundle-manifest.json'))) then
  begin
    Result := ExpandConstant('{cm:TitanXMissing}');
    Exit;
  end;
#endif
  { A stopped station may no longer have a process from which to
    recover the original arguments. }
  if not PreviousSplit then PreviousMode := 0;
  ExtractTemporaryFile('windows-upgrade-mode.ps1');
  ExtractTemporaryFile('windows-process-launch.cs');
  { Avoid starting a second collector when the registered installation
    is running from a different directory. }
  if (OldDir <> '') and DirExists(OldDir) and
      (CompareText(RemoveBackslashUnlessRoot(OldDir), Dir) <> 0) then
  begin
    if not InspectStation(OldDir, '', Code) then
      Result := ExpandConstant('{cm:UnknownUpdateLauncher}')
    else if Code <> 0 then
      Result := ExpandConstant('{cm:StationStillRunning}');
    if Result <> '' then
    begin
      Log(Result);
      Exit;
    end;
  end;
  { Capture this before files are replaced. A stopped installation has no
    launcher to resume and must not look like a fresh installation. }
  HasStation := FileExists(AddBackslash(Dir) + 'decklab.exe') or FileExists(AddBackslash(Dir) + 'seriald.exe');
  ExistingInstall := HasStation or (Edition <> '') or (OldDir <> '');
  if not IsAutomaticUpdate and not HasStation then Exit;
  if InspectStation(Dir, ' -StopSplitStation', Code) then
  begin
    if Code = 4 then
    begin
      Result := ExpandConstant('{cm:CloseOtherSession}');
      Log(Result);
      Exit;
    end;
    if Code = 5 then
    begin
      Result := ExpandConstant('{cm:StationStillRunning}');
      Log(Result);
      Exit;
    end;
    { 1..4 old launchers, +4 for confirmed split shutdown, +8 for tray. }
    if (((Code div 65536 >= 1) and (Code div 65536 <= 8)) or
        ((Code div 65536 >= 13) and (Code div 65536 <= 16))) and (Code mod 65536 > 0) then
    begin
      PreviousDir := Dir;
      PreviousMode := Code div 65536;
      PreviousTray := PreviousMode > 8;
      if PreviousTray then PreviousMode := PreviousMode - 8;
      PreviousSplit := PreviousMode > 4;
      if PreviousSplit then
      begin
        PreviousMode := PreviousMode - 4;
        Log('Previous DeckLab station and its workers stopped.');
      end;
      PreviousPort := Code mod 65536;
      Log('Will resume the installed DeckLab host on port ' + IntToStr(PreviousPort));
    end
    else if Code <> 0 then
      Result := ExpandConstant('{cm:UnknownUpdateLauncher}');
  end
  else
    Result := ExpandConstant('{cm:UnknownUpdateLauncher}');
  if Result <> '' then
  begin
    Log(Result);
    Exit;
  end;
  if IsAutomaticUpdate and (PreviousMode = 0) then
  begin
    Result := ExpandConstant('{cm:UnknownUpdateLauncher}');
    Log(Result);
  end;
end;

function RetirementRequired(Dir: String): Boolean;
begin
  Result := FileExists(AddBackslash(Dir) + 'bundle-manifest.json') or
    DirExists(AddBackslash(Dir) + '.decklab-retirement-7f0a36e6') or
    DirExists(AddBackslash(Dir) + '.decklab-retirement-7f0a36e6.closed');
end;

function RunRetirement(Phase: String): String;
var
  Code: Integer;
  Details: TArrayOfString;
  Note, TitanXArgument: String;
begin
  Result := '';
  try
    if not RetirementToolsReady then
    begin
      ExtractTemporaryFile('windows-upgrade-transaction.ps1');
      ExtractTemporaryFile('windows-transaction-file.cs');
      ExtractTemporaryFile('windows-retirement-scope.json');
      ExtractTemporaryFile('bundle-manifest.json');
      RetirementToolsReady := True;
    end;
    Code := -1;
    Note := ExpandConstant('{tmp}\decklab-retirement-error.txt');
    DeleteFile(Note);
    TitanXArgument := '';
    if PreserveTitanX then TitanXArgument := ' -PreserveTitanX';
    if not Exec(ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe'),
      '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
      ExpandConstant('{tmp}\windows-upgrade-transaction.ps1') + '" -Phase ' + Phase +
      ' -InstallDir "' + RetirementRoot + '" -Scope "' +
      ExpandConstant('{tmp}\windows-retirement-scope.json') + '" -ExpectedManifestSHA256 {#RetirementManifest}' +
      ' -IncomingManifest "' + ExpandConstant('{tmp}\bundle-manifest.json') + '"' +
      TitanXArgument +
      ' -RetirePillowAvif -NativeStation -NativeTerminalWorker' +
      ' -FailureNote "' + Note + '"', ExpandConstant('{tmp}'), SW_HIDE, ewWaitUntilTerminated, Code) or (Code <> 0) then
    begin
      Result := 'DeckLab could not finish ' + Phase + ' for the previous package files.';
      if LoadStringsFromFile(Note, Details) and (GetArrayLength(Details) > 0) then
        Result := Result + #13#10 + Details[0];
      Log(Result);
    end else Log('DeckLab retirement ' + Phase + ' completed.');
  except
    Result := 'Cannot run DeckLab migration: ' + GetExceptionMessage;
    Log(Result);
  end;
end;

function UndoRetirement: String;
begin
  Result := '';
  if RetirementRoot = '' then Exit;
  Result := RunRetirement('Rollback');
  if Result = '' then RetirementRoot := '';
end;

{ A volume root may grant read access to all local users. Give the owner,
  SYSTEM and administrators access at creation, before writing any files.
  Pass the same descriptor for the probe and the actual fresh directory. }
type
  TDirectorySecurity = record
    Size: LongWord;
    Descriptor: THandle;
    InheritHandle: Integer;
  end;

function ParseDirectorySecurity(Text: String; Revision: LongWord;
  var Descriptor: THandle; Length: THandle): Integer;
  external 'ConvertStringSecurityDescriptorToSecurityDescriptorW@advapi32.dll stdcall';
function CreateInstallDirectory(Path: String; var Security: TDirectorySecurity): Integer;
  external 'CreateDirectoryW@kernel32.dll stdcall';
function ReleaseDescriptor(Descriptor: THandle): THandle;
  external 'LocalFree@kernel32.dll stdcall';

function CreatePrivateDirectory(Dir: String): Boolean;
var
  Security: TDirectorySecurity;
begin
  Result := False;
  Security.Size := SizeOf(Security);
  Security.InheritHandle := 0;
  if ParseDirectorySecurity('D:P(A;OICI;FA;;;OW)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)',
      1, Security.Descriptor, 0) = 0 then Exit;
  try
    Result := CreateInstallDirectory(Dir, Security) <> 0;
  finally
    ReleaseDescriptor(Security.Descriptor);
  end;
end;

procedure ReleaseEmptyDirectory;
begin
  if CreatedFreshDir = '' then Exit;
  { Never recurse, including when the user returns from Preparing. }
  if not RemoveDir(CreatedFreshDir) then Log('New installation folder kept: ' + CreatedFreshDir);
  CreatedFreshDir := '';
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Dir, UndoError: String;
begin
  Result := '';
  if RetirementRoot <> '' then begin
    Result := UndoRetirement;
    if Result <> '' then Exit;
  end;
  ReleaseEmptyDirectory;
  Dir := RemoveBackslashUnlessRoot(ExpandConstant('{app}'));
  if PreviousSplit and (Dir <> PreviousDir) then
  begin
    Result := ExpandConstant('{cm:StoppedStationDirectory}');
    Log(Result);
    Exit;
  end;
  if (SuggestedFreshDir <> '') and (CompareText(Dir, SuggestedFreshDir) = 0) then
  begin
    { Do not adopt a directory that appeared after drive selection. }
    if not CreatePrivateDirectory(Dir) then
    begin
      Result := ExpandConstant('{cm:FreshDirectoryError}');
      Exit;
    end;
    CreatedFreshDir := Dir;
  end;
  Result := PrepareExistingInstall(Dir);
  if Result <> '' then begin
    ReleaseEmptyDirectory;
    Exit;
  end;
  if not RetirementRequired(Dir) then Exit;
  RetirementRoot := Dir;
  NativeInstallDone := False;
  RetirementAccepted := False;
  Result := RunRetirement('Prepare');
  if Result <> '' then begin
    UndoError := UndoRetirement;
    if UndoError <> '' then Result := Result + #13#10 + UndoError;
  end else if not DirExists(AddBackslash(Dir) + '.decklab-retirement-7f0a36e6') then
    RetirementRoot := '';
end;

procedure CurPageChanged(CurPageID: Integer);
var
  Error: String;
begin
  { Back from Preparing, including a Restart Manager prompt. }
  if (CurPageID < wpPreparing) and not NativeInstallDone then begin
    ReleaseEmptyDirectory;
    if RetirementRoot = '' then Exit;
    Error := UndoRetirement;
    if Error <> '' then Log(Error);
  end;
end;

procedure FinishRetirement;
var
  Error: String;
begin
  if RetirementRoot = '' then Exit;
  Error := RunRetirement('Accept');
  if Error = '' then RetirementAccepted := True
  else begin
    RetirementExitCode := 9;
    if not WizardSilent then MsgBox(Error, mbError, MB_OK);
  end;
end;

procedure CollectRetirement;
var
  Error: String;
begin
  if (RetirementRoot = '') or not RetirementAccepted then Exit;
  Error := RunRetirement('Clean');
  if Error = '' then RetirementRoot := ''
  else begin
    RetirementExitCode := 9;
    if not WizardSilent then MsgBox(Error, mbError, MB_OK);
  end;
end;

function GetCustomSetupExitCode: Integer;
begin
  Result := RetirementExitCode;
end;

function OfferDefaultStart: Boolean;
begin
  Result := not ExistingInstall and (PreviousMode = 0) and (RetirementExitCode = 0);
end;

function OfferManualStart: Boolean;
begin
  Result := ExistingInstall and (PreviousMode = 0) and (RetirementExitCode = 0);
end;

function HostProgram(UseTray: Boolean): String;
begin
  { Only a cancelled upgrade may need the old command-line launchers. }
  if UseTray then
    Result := AddBackslash(PreviousDir) + 'decklab-tray.exe'
  else if (PreviousMode = 2) or (PreviousMode = 3) then
    Result := ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe')
  else Result := AddBackslash(PreviousDir) + 'decklab.exe';
end;

function HostArguments(UseTray: Boolean): String;
var
  Launcher: String;
begin
  if UseTray then
  begin
    if (PreviousMode = 2) or (PreviousMode = 3) then Result := '--bind 0.0.0.0'
    else Result := '--bind 127.0.0.1';
    { Resume the station only. The update page reconnects in its original tab. }
    Result := Result + ' --port ' + IntToStr(PreviousPort) + ' --no-browser';
  end
  else if (PreviousMode = 2) or (PreviousMode = 3) then
  begin
    if PreviousMode = 2 then Launcher := 'Start-decklab-LAN.ps1'
    else Launcher := 'Start-decklab-LAN-Open.ps1';
    Result := '-NoProfile -ExecutionPolicy Bypass -File "' + AddBackslash(PreviousDir) +
      Launcher + '" -Port ' + IntToStr(PreviousPort);
  end else begin
    Result := '--bind 127.0.0.1 --port ' + IntToStr(PreviousPort);
    if PreviousMode = 4 then Result := Result + ' --no-browser';
    if PreviousSplit then Result := 'station ' + Result;
  end;
end;

procedure ResumeHost(UseTray: Boolean);
var
  Code: Integer;
begin
  if not ExecAsOriginalUser(HostProgram(UseTray), HostArguments(UseTray), PreviousDir,
    SW_SHOW, ewNoWait, Code) then
  begin
    Log('Failed to resume DeckLab: ' + IntToStr(Code));
    if NativeInstallDone then RetirementExitCode := 9;
    if not WizardSilent then MsgBox(ExpandConstant('{cm:ResumeFailed}'), mbError, MB_OK);
  end;
end;

procedure DeinitializeSetup;
var
  Error: String;
begin
  if NativeInstallDone then Exit;
  ReleaseEmptyDirectory;
  Error := UndoRetirement;
  if Error <> '' then Log(Error)
  { Rollback restores retired files only. Never launch a partially replaced bundle. }
  else if PreviousSplit and not NativeInstallStarted then ResumeHost(PreviousTray);
end;

#if FileExists(BundleDir + "\usb-driver\spacemit_usb.inf")
var
  DriverProbeDone, CompatibleDriverInstalled: Boolean;

function UsbDriverNeeded: Boolean;
var
  ProbeResult: Integer;
begin
  Result := False;
  if IsAutomaticUpdate then Exit;
  if not DriverProbeDone then
  begin
    ExtractTemporaryFile('Install-decklab-USB-Driver.ps1');
    CompatibleDriverInstalled :=
      Exec(ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe'),
        '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' +
        ExpandConstant('{tmp}\Install-decklab-USB-Driver.ps1') + '" -DetectOnly',
        ExpandConstant('{tmp}'), SW_HIDE, ewWaitUntilTerminated, ProbeResult) and (ProbeResult = 0);
    DriverProbeDone := True;
    if CompatibleDriverInstalled then
      Log('Compatible USB flashing driver detected; skipping driver task.');
  end;
  Result := not CompatibleDriverInstalled;
end;
#endif

function GetDriveType(RootPath: String): LongWord;
  external 'GetDriveTypeW@kernel32.dll stdcall';

function DriveTarget(Name, Buffer: String; Capacity: LongWord): LongWord;
  external 'QueryDosDeviceW@kernel32.dll stdcall';
function VolumeRoot(Drive, Buffer: String; Capacity: LongWord): Integer;
  external 'GetVolumeNameForVolumeMountPointW@kernel32.dll stdcall';
function VolumeInfo(Drive: String; LabelBuffer: THandle; LabelSize: LongWord;
  Serial, ComponentSize, Flags: THandle; FileSystem: String; Capacity: LongWord): Integer;
  external 'GetVolumeInformationW@kernel32.dll stdcall';
function CreateProbeFile(Name: String; Access, Share: LongWord; Security: THandle;
  Disposition, Flags: LongWord; Template: THandle): THandle;
  external 'CreateFileW@kernel32.dll stdcall';
function CloseProbe(Handle: THandle): Integer;
  external 'CloseHandle@kernel32.dll stdcall';

{ Use real NTFS volume roots, as required by the upgrade transaction.
  SUBST aliases can report DRIVE_FIXED even when they point inside C:. }
function SupportsUpgrade(Drive: String): Boolean;
var
  Buffer: String;
begin
  Result := False;
  SetLength(Buffer, 512);
  if DriveTarget(Copy(Drive, 1, 2), Buffer, Length(Buffer)) = 0 then Exit;
  if Copy(Buffer, 1, 4) = '\??\' then Exit;
  if VolumeRoot(Drive, Buffer, Length(Buffer)) = 0 then Exit;
  if VolumeInfo(Drive, 0, 0, 0, 0, 0, Buffer, Length(Buffer)) = 0 then Exit;
  Result := Copy(Buffer, 1, 5) = 'NTFS' + #0;
end;

{ Test create, write and delete access only inside a new directory. }
function CanInstallIn(Dir: String): Boolean;
var
  Probe: THandle;
begin
  Result := False;
  if DirExists(Dir) or FileExists(Dir) then Exit;
  if not CreatePrivateDirectory(Dir) then Exit;
  try
    { GENERIC_WRITE | DELETE, CREATE_NEW, DELETE_ON_CLOSE | TEMPORARY.
      A failed permission check must not leave a probe file behind. }
    Probe := CreateProbeFile(AddBackslash(Dir) + 'dlb.tmp', $40010000, 0, 0, 1, $04000100, 0);
    if Probe <> THandle(-1) then Result := CloseProbe(Probe) <> 0;
  finally
    if not RemoveDir(Dir) then
    begin
      Log('Could not remove installation probe directory: ' + Dir);
      Result := False;
    end;
  end;
end;

function PreferredDataDrive: String;
var
  Letter: Integer;
  Drive: String;
  Free, Total, BestFree: Int64;
begin
  Result := '';
  BestFree := 0;
  for Letter := Ord('A') to Ord('Z') do
  begin
    if Letter = Ord('C') then Continue;
    Drive := Chr(Letter) + ':\';
    if GetDriveType(Drive) <> 3 then Continue;
    if not GetSpaceOnDisk64(Drive, Free, Total) or (Free <= BestFree) then Continue;
    if not SupportsUpgrade(Drive) then Continue;
    if CanInstallIn(Drive + 'decklab-installed') then
    begin
      BestFree := Free;
      Result := Drive;
    end;
  end;
end;

#ifdef StationDockerInstaller
function DockerInstallerCommand(Param: String): String;
var
  Raw: AnsiString;
  Script: String;
begin
  if not LoadStringFromFile(ExpandConstant('{app}\_internal\station-docker-installer.txt'), Raw) then
    RaiseException('Private Docker installer path is missing.');
  Script := UTF8Decode(Raw);
  Result := '/D /S /C "pushd "' + ExtractFileDir(Script) + '" && (call "' + ExtractFileName(Script) + '" & popd)"';
end;
#else
function WingetPath(Param: String): String;
begin
  Result := ExpandConstant('{localappdata}\Microsoft\WindowsApps\winget.exe');
end;

function CanInstallRancherDesktop: Boolean;
begin
  Result := FileExists(WingetPath('')) and
    not FileExists(ExpandConstant('{pf64}\Rancher Desktop\Rancher Desktop.exe')) and
    not FileExists(ExpandConstant('{localappdata}\Programs\Rancher Desktop\Rancher Desktop.exe'));
end;
#endif

function DefaultInstallDir(Param: String): String;
var
  SourceDir, ParentDir, DataDrive: String;
begin
  SourceDir := ExpandConstant('{src}');
  ParentDir := ExtractFileDir(SourceDir);
  { Keep a source checkout's runtime installation outside its build directory. }
  if (CompareText(ExtractFileName(SourceDir), 'dist') = 0) and
     FileExists(AddBackslash(ParentDir) + 'decklab_windows.py') then
    SourceDir := ParentDir;
  { Registered upgrades use UsePreviousAppDir. Also find older portable
    installations and their retained data before choosing a fresh location. }
  Result := AddBackslash(SourceDir) + 'decklab-installed';
  if FileExists(AddBackslash(Result) + 'decklab.exe') or
     FileExists(AddBackslash(Result) + 'seriald.exe') or
     DirExists(AddBackslash(Result) + 'data') then Exit;
  Result := AddBackslash(SourceDir) + 'seriald-installed';
  if FileExists(AddBackslash(Result) + 'seriald.exe') then Exit;
  DataDrive := PreferredDataDrive();
  if DataDrive <> '' then begin
    Result := DataDrive + 'decklab-installed';
    SuggestedFreshDir := Result;
  end else Result := ExpandConstant('{localappdata}\Programs\DeckLab');
end;

#ifdef StationRootDigest
procedure CheckStationRoot;
var
  Status: Integer;
  Mode: String;
begin
  Status := -1;
  { A user-requested update has a desktop. Unattended IT deployments
    must not wait for an invisible current-user certificate dialog. }
  Mode := '';
  if WizardSilent and not IsAutomaticUpdate then Mode := ' -CheckOnly';
  try
    ExtractTemporaryFile('windows-station-ca.ps1');
    if Exec(ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe'),
      '-NoProfile -NonInteractive -ExecutionPolicy RemoteSigned -File "' +
      ExpandConstant('{tmp}\windows-station-ca.ps1') + '" -Certificate "' +
      ExpandConstant('{app}\_internal\station-root-ca.cer') + '" -Sha256 {#StationRootDigest}' + Mode,
      ExpandConstant('{tmp}'), SW_HIDE, ewWaitUntilTerminated, Status) and (Status = 0) then
    begin
      Log('Organization HTTPS root is present.');
      Exit;
    end;
  except
    Status := -1;
  end;
  Log('Organization HTTPS root not confirmed: ' + IntToStr(Status));
  if not WizardSilent then
    MsgBox(ExpandConstant('{cm:StationTrustPending}'), mbInformation, MB_OK);
end;
#endif

procedure CurStepChanged(CurStep: TSetupStep);
var
  LanguageFile, LanguageCode: String;
#if FileExists(BundleDir + "\usb-driver\spacemit_usb.inf")
  DriverResult: Integer;
#endif
begin
  if CurStep = ssInstall then NativeInstallStarted := True;
  if CurStep = ssDone then
  begin
    CollectRetirement;
    if RetirementExitCode = 0 then RemoveLegacyLaunchers;
  end;
  if CurStep = ssPostInstall then
  begin
    NativeInstallDone := True;
    FinishRetirement;
    LanguageFile := ExpandConstant('{app}\data\ui-language.txt');
    { Preserve existing defaults when upgrading or adopting a portable install. }
    if not FileExists(LanguageFile) then
    begin
      if ActiveLanguage = 'chinesesimplified' then
        LanguageCode := 'zh-CN'
      else
        LanguageCode := 'en';
      if not SaveStringToFile(LanguageFile, LanguageCode + #13#10, False) then
        RaiseException('Cannot save the application default language.');
    end;
#if FileExists(BundleDir + "\usb-driver\spacemit_usb.inf")
    if UsbDriverNeeded and WizardIsTaskSelected('usbdriver') then
    begin
      DriverResult := -1;
      if not Exec(ExpandConstant('{sysnative}\WindowsPowerShell\v1.0\powershell.exe'),
        '-NoProfile -ExecutionPolicy Bypass -File "' + ExpandConstant('{app}\Install-decklab-USB-Driver.ps1') + '"',
        ExpandConstant('{app}'), SW_SHOW, ewWaitUntilTerminated, DriverResult) or (DriverResult <> 0) then
      begin
        Log('USB driver installation did not complete: ' + IntToStr(DriverResult));
        if WizardSilent and (DriverResult <> 1223) then
          RaiseException('USB driver installation did not complete. Run Install-decklab-USB-Driver.cmd.');
        if not WizardSilent then
          MsgBox(ExpandConstant('{cm:UsbDriverSkipped}'), mbInformation, MB_OK);
      end;
    end;
#endif
#ifdef StationRootDigest
    if RetirementExitCode = 0 then CheckStationRoot;
#endif
    { Ordinary [Run] entries execute before ssPostInstall. Resume only after
      the new files are installed and their retirement transaction accepted. }
    if (PreviousMode <> 0) and (RetirementExitCode = 0) then ResumeHost(True);
  end;
end;
