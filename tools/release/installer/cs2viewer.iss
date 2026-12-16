; tools/release/installer/cs2viewer.iss - Windows installer for the desktop build.
;
; Built by tools/release/builddesktop (go run ./tools/release/builddesktop), which passes /DAppVersion, /DSourceDir
; (dist\CS2Viewer) and /DWebView2Bootstrapper. Per-user install: no admin
; prompt, and the app never writes to its own folder. Its data lives where the
; user chose on the "Where should your matches be stored?" page - by default
; %LOCALAPPDATA%\CS2Viewer (internal/paths). Any other choice is written to
; {app}\datadir.txt, which the app reads at start (paths.ReadDataLocation);
; /DATADIR=<folder> sets it for a silent install. Uninstalling removes that
; file and leaves the user's matches, settings and extracted icons alone.
;
; WebView2 is what draws the window. Windows 10/11 almost always has it; when
; it doesn't, Microsoft's bootstrapper installs it (it downloads the runtime).
; If that fails anyway, the app (internal/desktop) falls back to the default browser.

#ifndef AppVersion
  #define AppVersion "dev"
#endif

[Setup]
AppId={{6B1F3C52-8E0D-4B8A-9C43-2D7E5A1F9B60}
AppName=CS2 Demo Viewer
AppVersion={#AppVersion}
DefaultDirName={localappdata}\Programs\CS2 Demo Viewer
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
OutputBaseFilename=CS2Viewer-Setup-{#AppVersion}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
UninstallDisplayIcon={app}\CS2Viewer.exe

[Tasks]
Name: "desktopicon"; Description: "Create a &desktop shortcut"; Flags: unchecked

[Files]
Source: "{#SourceDir}\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#WebView2Bootstrapper}"; DestDir: "{tmp}"; Flags: deleteafterinstall; Check: NeedsWebView2

[UninstallDelete]
Type: files; Name: "{app}\datadir.txt"

[Icons]
Name: "{userprograms}\CS2 Demo Viewer"; Filename: "{app}\CS2Viewer.exe"
Name: "{userdesktop}\CS2 Demo Viewer"; Filename: "{app}\CS2Viewer.exe"; Tasks: desktopicon

[Run]
Filename: "{tmp}\MicrosoftEdgeWebview2Setup.exe"; Parameters: "/silent /install"; \
    StatusMsg: "Installing the Microsoft Edge WebView2 Runtime..."; \
    Check: NeedsWebView2; Flags: waituntilterminated
Filename: "{app}\CS2Viewer.exe"; Description: "Launch CS2 Demo Viewer"; \
    Flags: nowait postinstall skipifsilent

[Code]
const
  WebView2Key = 'Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}';

function HasWebView2At(RootKey: Integer; SubKey: String): Boolean;
var
  V: String;
begin
  Result := RegQueryStringValue(RootKey, SubKey, 'pv', V) and (V <> '') and (V <> '0.0.0.0');
end;

// Microsoft's documented detection: a non-empty, non-zero 'pv' under the
// runtime's client key, per-machine (either registry view) or per-user.
function NeedsWebView2: Boolean;
begin
  Result := not (HasWebView2At(HKLM, 'SOFTWARE\WOW6432Node\' + WebView2Key)
              or HasWebView2At(HKLM, 'SOFTWARE\' + WebView2Key)
              or HasWebView2At(HKCU, 'Software\' + WebView2Key));
end;

// --- where the data goes ---
var
  DataDirPage: TInputDirWizardPage;

function DefaultDataDir: String;
begin
  Result := ExpandConstant('{localappdata}\CS2Viewer');
end;

function ChosenDataDir: String;
begin
  Result := RemoveBackslashUnlessRoot(Trim(DataDirPage.Values[0]));
end;

// /DATADIR= wins (scripted installs), then the folder chosen last time (an
// update re-offers it), then the default.
procedure InitializeWizard;
var
  V: String;
begin
  DataDirPage := CreateInputDirPage(wpSelectDir,
    'Where should your matches be stored?',
    'Demos, processed matches, clips and settings are kept in this folder.',
    'Original demos are 200-400 MB each, so pick a drive with room.' + #13#10#13#10 +
    'Already have a library? Pick its folder. Changing this later does not move your ' +
    'data - move the folder yourself while the app is closed, then pick it here.',
    False, '');
  DataDirPage.Add('');
  V := ExpandConstant('{param:DATADIR|}');
  if V = '' then
    V := GetPreviousData('DataDir', DefaultDataDir);
  DataDirPage.Values[0] := V;
end;

procedure RegisterPreviousData(PreviousDataKey: Integer);
begin
  SetPreviousData(PreviousDataKey, 'DataDir', ChosenDataDir);
end;

function IsAbsolutePath(P: String): Boolean;
begin
  Result := ((Length(P) >= 3) and (P[2] = ':') and (P[3] = '\')) or (Copy(P, 1, 2) = '\\');
end;

function NextButtonClick(CurPageID: Integer): Boolean;
var
  D, App: String;
begin
  Result := True;
  if CurPageID <> DataDirPage.ID then
    exit;
  D := ChosenDataDir;
  if not IsAbsolutePath(D) then begin
    MsgBox('Choose a full folder path, such as D:\CS2Viewer.', mbError, MB_OK);
    Result := False;
    exit;
  end;
  // An update or uninstall rewrites the program folder - never keep matches there.
  App := AddBackslash(Lowercase(WizardDirValue));
  if Pos(App, AddBackslash(Lowercase(D))) = 1 then begin
    MsgBox('Keep your matches outside the program folder (' + WizardDirValue + ').',
      mbError, MB_OK);
    Result := False;
  end;
end;

function UpdateReadyMemo(Space, NewLine, MemoUserInfoInfo, MemoDirInfo, MemoTypeInfo,
  MemoComponentsInfo, MemoGroupInfo, MemoTasksInfo: String): String;
begin
  Result := MemoDirInfo + NewLine + NewLine + 'Matches and settings:' + NewLine +
    Space + ChosenDataDir;
  if MemoTasksInfo <> '' then
    Result := Result + NewLine + NewLine + MemoTasksInfo;
end;

// The default needs no file, so a default install behaves exactly as before
// the choice existed; any other folder is written for the app to read.
procedure CurStepChanged(CurStep: TSetupStep);
var
  F, D: String;
  Lines: TArrayOfString;
begin
  if CurStep <> ssPostInstall then
    exit;
  F := ExpandConstant('{app}\datadir.txt');
  D := ChosenDataDir;
  if CompareText(D, RemoveBackslashUnlessRoot(DefaultDataDir)) = 0 then begin
    DeleteFile(F);
    exit;
  end;
  ForceDirectories(D);
  SetArrayLength(Lines, 1);
  Lines[0] := D;
  if not SaveStringsToUTF8File(F, Lines, False) then
    MsgBox('Could not record the data folder in ' + F + '. The app will use ' +
      DefaultDataDir + ' instead.', mbError, MB_OK);
end;
