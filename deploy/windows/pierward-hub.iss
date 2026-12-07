#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif
#ifndef AppNumericVersion
  #define AppNumericVersion AppVersion
#endif
#ifndef BinaryPath
  #define BinaryPath "..\..\bin\dist\pierward-hub-windows-amd64.exe"
#endif
#ifndef OutputDir
  #define OutputDir "..\..\bin\dist"
#endif
#ifndef OutputBaseFilename
  #define OutputBaseFilename "pierward-hub-setup-windows-amd64"
#endif

[Setup]
AppId={{7E8B4A1C-9D3F-4F2A-8C5E-1A2B3C4D5E6F}
AppName=PierWard Hub
AppVersion={#AppVersion}
AppVerName=PierWard Hub {#AppVersion}
AppPublisher=PierWard
AppPublisherURL=https://github.com/WareSkop/PierWard
AppSupportURL=https://github.com/WareSkop/PierWard/issues
AppUpdatesURL=https://github.com/WareSkop/PierWard/releases
VersionInfoVersion={#AppNumericVersion}
DefaultDirName={autopf}\PierWard\Hub
DefaultGroupName=PierWard Hub
DisableProgramGroupPage=yes
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
PrivilegesRequired=admin
CloseApplications=yes
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
OutputDir={#OutputDir}
OutputBaseFilename={#OutputBaseFilename}

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"
Name: "german"; MessagesFile: "compiler:Languages\German.isl"

[Tasks]
Name: "installservice"; Description: "Install and start PierWard Hub as a Windows Service (PierWardHub)"
Name: "firewall"; Description: "Add Windows Firewall inbound rule for PierWard Hub"

[Files]
Source: "{#BinaryPath}"; DestDir: "{app}"; DestName: "pierward-hub.exe"; Flags: ignoreversion
Source: "service-helper.ps1"; DestDir: "{app}"; Flags: ignoreversion

[INI]
Filename: "{app}\PierWard Hub Web UI.url"; Section: "InternetShortcut"; Key: "URL"; String: "{code:GetWebUiUrl}"

[Icons]
Name: "{group}\PierWard Hub Web UI"; Filename: "{app}\PierWard Hub Web UI.url"
Name: "{group}\PierWard Hub Data Directory"; Filename: "{code:GetDataDir}"
Name: "{group}\Uninstall PierWard Hub"; Filename: "{uninstallexe}"

[Code]
var
  ConfigPage: TInputQueryWizardPage;

function CleanArgValue(const Value: string): string;
begin
  Result := Trim(Value);
  StringChangeEx(Result, '"', '', True);
end;

procedure InitializeWizard;
var
  DefaultDataDir: string;
begin
  DefaultDataDir := ExpandConstant('{commonappdata}\PierWard\Hub');

  ConfigPage := CreateInputQueryPage(
    wpSelectDir,
    'PierWard Hub Configuration',
    'Configure Hub service parameters',
    'Specify the listener, data directory, and optional update settings. ' +
    'Existing settings are preserved on upgrade.'
  );

  ConfigPage.Add('Listen Address:', False);
  ConfigPage.Add('Data Directory:', False);
  ConfigPage.Add('Public URL (optional, e.g. https://hub.example.org):', False);
  ConfigPage.Add('GitHub Release Repository:', False);
  ConfigPage.Add('Log Level (debug, info, warn, error):', False);

  ConfigPage.Values[0] := ExpandConstant('{param:LISTEN|' + GetPreviousData('Listen', ':8090') + '}');
  ConfigPage.Values[1] := ExpandConstant('{param:DATADIR|' + GetPreviousData('DataDir', DefaultDataDir) + '}');
  ConfigPage.Values[2] := ExpandConstant('{param:PUBLICURL|' + GetPreviousData('PublicUrl', '') + '}');
  ConfigPage.Values[3] := ExpandConstant('{param:RELEASEREPO|' + GetPreviousData('ReleaseRepo', 'https://github.com/WareSkop/PierWard') + '}');
  ConfigPage.Values[4] := ExpandConstant('{param:LOGLEVEL|' + GetPreviousData('LogLevel', 'info') + '}');
end;

procedure RegisterPreviousData(PreviousDataKey: Integer);
begin
  SetPreviousData(PreviousDataKey, 'Listen', CleanArgValue(ConfigPage.Values[0]));
  SetPreviousData(PreviousDataKey, 'DataDir', CleanArgValue(ConfigPage.Values[1]));
  SetPreviousData(PreviousDataKey, 'PublicUrl', CleanArgValue(ConfigPage.Values[2]));
  SetPreviousData(PreviousDataKey, 'ReleaseRepo', CleanArgValue(ConfigPage.Values[3]));
  SetPreviousData(PreviousDataKey, 'LogLevel', CleanArgValue(ConfigPage.Values[4]));
end;

function GetListen(Param: string): string;
begin
  Result := CleanArgValue(ConfigPage.Values[0]);
  if Result = '' then
    Result := ':8090';
end;

function GetDataDir(Param: string): string;
begin
  Result := CleanArgValue(ConfigPage.Values[1]);
  if Result = '' then
    Result := ExpandConstant('{commonappdata}\PierWard\Hub');
end;

function GetPublicUrl(Param: string): string;
begin
  Result := CleanArgValue(ConfigPage.Values[2]);
end;

function GetReleaseRepo(Param: string): string;
begin
  Result := CleanArgValue(ConfigPage.Values[3]);
end;

function GetLogLevel(Param: string): string;
begin
  Result := CleanArgValue(ConfigPage.Values[4]);
  if Result = '' then
    Result := 'info';
end;

function GetWebUiUrl(Param: string): string;
var
  ListenVal: string;
  ColonPos: Integer;
  PortPart: string;
begin
  ListenVal := GetListen('');
  ColonPos := Pos(':', ListenVal);
  if ColonPos > 0 then
    PortPart := Copy(ListenVal, ColonPos + 1, Length(ListenVal) - ColonPos)
  else
    PortPart := '8090';
  if PortPart = '' then
    PortPart := '8090';
  Result := 'http://localhost:' + PortPart;
end;

function PrepareToInstall(var NeedsRestart: Boolean): string;
var
  ResultCode: Integer;
begin
  Exec(
    ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoProfile -ExecutionPolicy Bypass -Command "Stop-Service -Name ''PierWardHub'' -Force -ErrorAction SilentlyContinue"',
    '',
    SW_HIDE,
    ewWaitUntilTerminated,
    ResultCode
  );
  Result := '';
end;

[Run]
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -ExecutionPolicy Bypass -File ""{app}\service-helper.ps1"" -Component hub -Action install -ExePath ""{app}\pierward-hub.exe"" -Listen ""{code:GetListen}"" -DataDir ""{code:GetDataDir}"" -PublicUrl ""{code:GetPublicUrl}"" -ReleaseRepo ""{code:GetReleaseRepo}"" -LogLevel ""{code:GetLogLevel}"""; Tasks: installservice; Flags: runhidden waituntilterminated
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -ExecutionPolicy Bypass -File ""{app}\service-helper.ps1"" -Component hub -Action firewall-add -ExePath ""{app}\pierward-hub.exe"" -Listen ""{code:GetListen}"""; Tasks: firewall; Flags: runhidden waituntilterminated

[UninstallRun]
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -ExecutionPolicy Bypass -File ""{app}\service-helper.ps1"" -Component hub -Action uninstall -ExePath ""{app}\pierward-hub.exe"""; Flags: runhidden waituntilterminated; RunOnceId: "UninstallPierWardHubService"
