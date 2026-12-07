#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif
#ifndef AppNumericVersion
  #define AppNumericVersion AppVersion
#endif
#ifndef BinaryPath
  #define BinaryPath "..\..\bin\dist\pierward-proxy-windows-amd64.exe"
#endif
#ifndef OutputDir
  #define OutputDir "..\..\bin\dist"
#endif
#ifndef OutputBaseFilename
  #define OutputBaseFilename "pierward-proxy-setup-windows-amd64"
#endif

[Setup]
AppId={{4A9C2E7B-6F1D-4B8E-9A3C-5D6E7F8A9B0C}
AppName=PierWard Proxy-Agent
AppVersion={#AppVersion}
AppVerName=PierWard Proxy-Agent {#AppVersion}
AppPublisher=PierWard
AppPublisherURL=https://github.com/WareSkop/PierWard
AppSupportURL=https://github.com/WareSkop/PierWard/issues
AppUpdatesURL=https://github.com/WareSkop/PierWard/releases
VersionInfoVersion={#AppNumericVersion}
DefaultDirName={autopf}\PierWard\Proxy
DefaultGroupName=PierWard Proxy-Agent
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
Name: "installservice"; Description: "Install and start PierWard Proxy-Agent as a Windows Service (PierWardProxy)"
Name: "firewall"; Description: "Add Windows Firewall inbound rule for PierWard Proxy-Agent"

[Files]
Source: "{#BinaryPath}"; DestDir: "{app}"; DestName: "pierward-proxy.exe"; Flags: ignoreversion
Source: "service-helper.ps1"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\PierWard Proxy-Agent Data Directory"; Filename: "{code:GetDataDir}"
Name: "{group}\Uninstall PierWard Proxy-Agent"; Filename: "{uninstallexe}"

[Code]
var
  HubPage: TInputQueryWizardPage;
  LocalPage: TInputQueryWizardPage;

function CleanArgValue(const Value: string): string;
begin
  Result := Trim(Value);
  StringChangeEx(Result, '"', '', True);
end;

procedure InitializeWizard;
var
  DefaultDataDir: string;
begin
  DefaultDataDir := ExpandConstant('{commonappdata}\PierWard\Proxy');

  HubPage := CreateInputQueryPage(
    wpSelectDir,
    'PierWard Hub Connection',
    'Configure upstream Hub connection for Proxy-Agent',
    'Enter the Hub Proxy WebSocket URL and token. ' +
    'Leave the token blank when upgrading an existing installation to keep the current service credentials.'
  );

  HubPage.Add('Hub WebSocket URL (e.g. wss://hub.example.org/api/v1/proxy/ws):', False);
  HubPage.Add('Proxy / Enrollment Token (leave blank on upgrade to keep existing):', True);
  HubPage.Add('Proxy ID (optional):', False);
  HubPage.Add('Proxy Name (optional):', False);

  HubPage.Values[0] := ExpandConstant('{param:HUBURL|' + GetPreviousData('HubUrl', '') + '}');
  HubPage.Values[1] := ExpandConstant('{param:TOKEN|}');
  HubPage.Values[2] := ExpandConstant('{param:PROXYID|' + GetPreviousData('ProxyId', '') + '}');
  HubPage.Values[3] := ExpandConstant('{param:PROXYNAME|' + GetPreviousData('ProxyName', '') + '}');

  LocalPage := CreateInputQueryPage(
    HubPage.ID,
    'Local Listener & Storage',
    'Configure downstream agent listener and data directory',
    'Specify the local listen address for downstream agents and the Proxy-Agent data directory.'
  );

  LocalPage.Add('Listen Address:', False);
  LocalPage.Add('Data Directory:', False);

  LocalPage.Values[0] := ExpandConstant('{param:LISTEN|' + GetPreviousData('Listen', ':8443') + '}');
  LocalPage.Values[1] := ExpandConstant('{param:DATADIR|' + GetPreviousData('DataDir', DefaultDataDir) + '}');
end;

procedure RegisterPreviousData(PreviousDataKey: Integer);
begin
  SetPreviousData(PreviousDataKey, 'HubUrl', CleanArgValue(HubPage.Values[0]));
  { Token is intentionally NEVER persisted to previous-data registry }
  SetPreviousData(PreviousDataKey, 'ProxyId', CleanArgValue(HubPage.Values[2]));
  SetPreviousData(PreviousDataKey, 'ProxyName', CleanArgValue(HubPage.Values[3]));
  SetPreviousData(PreviousDataKey, 'Listen', CleanArgValue(LocalPage.Values[0]));
  SetPreviousData(PreviousDataKey, 'DataDir', CleanArgValue(LocalPage.Values[1]));
end;

function GetHubUrl(Param: string): string;
begin
  Result := CleanArgValue(HubPage.Values[0]);
end;

function GetToken(Param: string): string;
begin
  Result := CleanArgValue(HubPage.Values[1]);
end;

function GetProxyId(Param: string): string;
begin
  Result := CleanArgValue(HubPage.Values[2]);
end;

function GetProxyName(Param: string): string;
begin
  Result := CleanArgValue(HubPage.Values[3]);
end;

function GetListen(Param: string): string;
begin
  Result := CleanArgValue(LocalPage.Values[0]);
  if Result = '' then
    Result := ':8443';
end;

function GetDataDir(Param: string): string;
begin
  Result := CleanArgValue(LocalPage.Values[1]);
  if Result = '' then
    Result := ExpandConstant('{commonappdata}\PierWard\Proxy');
end;

function PrepareToInstall(var NeedsRestart: Boolean): string;
var
  ResultCode: Integer;
begin
  Exec(
    ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoProfile -ExecutionPolicy Bypass -Command "Stop-Service -Name ''PierWardProxy'' -Force -ErrorAction SilentlyContinue"',
    '',
    SW_HIDE,
    ewWaitUntilTerminated,
    ResultCode
  );
  Result := '';
end;

[Run]
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -ExecutionPolicy Bypass -File ""{app}\service-helper.ps1"" -Component proxy -Action install -ExePath ""{app}\pierward-proxy.exe"" -HubUrl ""{code:GetHubUrl}"" -Token ""{code:GetToken}"" -ProxyId ""{code:GetProxyId}"" -ProxyName ""{code:GetProxyName}"" -Listen ""{code:GetListen}"" -DataDir ""{code:GetDataDir}"""; Tasks: installservice; Flags: runhidden waituntilterminated
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -ExecutionPolicy Bypass -File ""{app}\service-helper.ps1"" -Component proxy -Action firewall-add -ExePath ""{app}\pierward-proxy.exe"" -Listen ""{code:GetListen}"""; Tasks: firewall; Flags: runhidden waituntilterminated

[UninstallRun]
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -ExecutionPolicy Bypass -File ""{app}\service-helper.ps1"" -Component proxy -Action uninstall -ExePath ""{app}\pierward-proxy.exe"""; Flags: runhidden waituntilterminated; RunOnceId: "UninstallPierWardProxyService"
