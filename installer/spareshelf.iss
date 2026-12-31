; Spareshelf installer.
;
; Per-user, under %LOCALAPPDATA%\Programs\Spareshelf, with no elevation.
;
; That choice is the point of this file. Before it, "installing" meant running
; the binary out of gui\bin inside the git checkout — which is a build artifact
; and is gitignored, so the sign-in entry pointed at a file that every rebuild
; replaced and `git clean` would delete outright. Autostart would then fail
; silently: no window, no error, and backups simply stop happening.
;
; Per-user rather than Program Files because nothing here needs admin. The
; config, the credentials and the backup history are all per-account already,
; so a machine-wide install would put the program somewhere its own data is not.
; It also means the installer never shows a UAC prompt, which matters for
; something that will be reinstalled every time a new version is built.

; The names that tell Spareshelf from anything else on the PC. try.ps1 gives this
; script others, so that trying it out never meets the Spareshelf that is there.
#ifndef AppName
  #define AppName      "Spareshelf"
#endif
#ifndef AppExeName
  #define AppExeName   "Spareshelf.exe"
#endif
#ifndef AppGuid
  #define AppGuid      "7F3C1A94-6E2B-4D58-9C11-A0F5D3B87E42"
#endif
; What it was called before 0.7.0. The update moves such an installation: see MoveFrom.
#ifndef OldName
  #define OldName      "FileSync"
#endif
#ifndef OldExeName
  #define OldExeName   "FileSync.exe"
#endif
; There as long as a Spareshelf or a FileSync runs that can be asked to quit
; (gui/outside.go), so this name has stayed.
#ifndef RunningMutex
  #define RunningMutex "dev.catualus.filesync.running"
#endif

#define AppPublisher  "Catualus"
#define AppURL        "https://github.com/catualus/spareshelf"
#define UninstallKey  "Software\Microsoft\Windows\CurrentVersion\Uninstall\{" + AppGuid + "}_is1"

; Passed in by build.ps1 from the VERSION file, so the installer, the
; executable's Properties panel and Add/Remove Programs cannot disagree.
#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif
#ifndef SourceDir
  #define SourceDir "..\gui\bin"
#endif
#ifndef OutputDir
  #define OutputDir "..\dist"
#endif

[Setup]
AppId={{{#AppGuid}}
AppName={#AppName}
AppVersion={#AppVersion}
AppVerName={#AppName} {#AppVersion}
AppPublisher={#AppPublisher}
AppPublisherURL={#AppURL}
AppSupportURL={#AppURL}
AppUpdatesURL={#AppURL}
VersionInfoVersion={#AppVersion}

; lowest + localappdata is what makes this install without a UAC prompt. There
; is no choice between this account and all of them: "for all users" put the
; program into the profile of whoever typed an administrator's password.
PrivilegesRequired=lowest
; An update goes where the program is already, apart from its folder's old name.
DefaultDirName={code:WhereTo}
UsePreviousAppDir=no
DefaultGroupName={#AppName}
DisableProgramGroupPage=yes

OutputDir={#OutputDir}
OutputBaseFilename=Spareshelf-Setup-{#AppVersion}
SetupIconFile=..\gui\build\windows\icon.ico
UninstallDisplayIcon={app}\{#AppExeName}
UninstallDisplayName={#AppName} {#AppVersion}

; Two programs of 12 and 40 MB: LZMA2/max costs a few seconds and saves most of it.
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible

; Without this an upgrade over a running copy fails with a file-in-use error
; and leaves a half-installed program behind. It is for one that doesn't quit
; when it is asked to (PrepareToInstall), like all before 0.3.0.
CloseApplications=yes
CloseApplicationsFilter=*.exe
RestartApplications=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
; Asked once. After that it is a switch in Spareshelf's Settings, and an update
; leaves it the way it is.
Name: "autostart"; Description: "Start {#AppName} when I sign in"; \
  GroupDescription: "Startup"; Check: IsFirstInstall
Name: "desktopicon"; Description: "Create a desktop shortcut"; \
  GroupDescription: "Shortcuts"; Flags: unchecked

[Files]
; First in the list, so that PrepareToInstall gets at it quickly.
Source: "{#SourceDir}\{#AppExeName}"; DestDir: "{app}"; Flags: ignoreversion
; What makes the backups. Spareshelf runs this one unless its settings name
; another, so it works on a PC where nobody has heard of restic, and with the
; release it was tested with. build.ps1 puts it here after checking that it is.
Source: "{#SourceDir}\restic.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "restic-LICENSE.txt"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\LICENSE"; DestDir: "{app}"; DestName: "LICENSE.txt"; Flags: ignoreversion
; Made by build\licences from what is in the program.
Source: "{#SourceDir}\THIRD-PARTY-LICENSES.txt"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{autoprograms}\{#AppName}"; Filename: "{app}\{#AppExeName}"
Name: "{autodesktop}\{#AppName}"; Filename: "{app}\{#AppExeName}"; Tasks: desktopicon

[Registry]
; Earlier versions started Spareshelf from the Run key. Windows did not launch it
; from there dependably — its Shell-Core log shows attempts ending with PID 0 —
; so the entry is removed on install rather than left as a second,
; non-working autostart that Task Manager would list as the one to look at.
; Only where a FileSync is updated: another program may have the same plain name.
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; \
  ValueType: none; ValueName: "{#OldName}"; Flags: deletevalue; Check: IsFromBefore
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run"; \
  ValueType: none; ValueName: "{#OldName}"; Flags: deletevalue; Check: IsFromBefore
; Whose notifications they were. Spareshelf puts its own there when it runs.
Root: HKCU; Subkey: "Software\Classes\AppUserModelId\{#OldName}"; Flags: deletekey; Check: IsFromBefore

[Run]
Filename: "{app}\{#AppExeName}"; Description: "Start {#AppName} now"; \
  Flags: nowait postinstall skipifsilent

[UninstallRun]
; Remove the sign-in task while the program that manages it is still there,
; then stop it before removing the files — otherwise the uninstaller leaves the
; exe behind and Add/Remove Programs reports success over a program still
; running. By now it has quit by itself, unless it is a version that can't be
; asked to, or one that hangs.
Filename: "{app}\{#AppExeName}"; Parameters: "--unregister-autostart"; \
  Flags: runhidden waituntilterminated; RunOnceId: "RemoveSignInTask"
Filename: "{cmd}"; Parameters: "/C taskkill /IM {#AppExeName} /F"; \
  Flags: runhidden; RunOnceId: "StopSpareshelf"

[UninstallDelete]
Type: dirifempty; Name: "{app}"

[Code]
#ifdef Trial
  #include "trial.iss"
#else
// NobodyThere reports whether this runs without anybody to answer a question.
function NobodyThere: Boolean;
begin
  if IsUninstaller then
    Result := UninstallSilent
  else
    Result := WizardSilent;
end;

// Say shows a message or asks a question. Answer is the one to go on with when
// no message boxes are wanted.
function Say(const Text: String; const Typ: TMsgBoxType; const Buttons, Answer: Integer): Integer;
begin
  Result := SuppressibleMsgBox(Text, Typ, Buttons, Answer);
end;
#endif

var
  // Decided before anything is installed, since the key is there afterwards.
  FirstInstall: Boolean;
  // Where it was installed before this, or "".
  Was: String;
  // Whether what is there is called by the name from before.
  WasOld: Boolean;
  // Whether this setup had a Spareshelf quit, until something has it start again.
  Stopped: Boolean;

function IsFirstInstall: Boolean;
begin
  Result := FirstInstall;
end;

function IsFromBefore: Boolean;
begin
  Result := WasOld;
end;

// WhereTo is the folder it is installed in: the one it was in, unless that has the
// name from before. Then it is the one of the new name next to it.
function WhereTo(Param: String): String;
begin
  if Was = '' then
    Result := ExpandConstant('{localappdata}\Programs\{#AppName}')
  else if CompareText(ExtractFileName(Was), '{#OldName}') = 0 then
    Result := ExtractFilePath(Was) + '{#AppName}'
  else
    Result := Was;
end;

// An update doesn't ask where.
function ShouldSkipPage(PageID: Integer): Boolean;
begin
  Result := (PageID = wpSelectDir) and not FirstInstall;
end;

// An older version over a newer one: it may not be able to read what the newer
// one has written into the settings. Spareshelf then leaves them alone and says
// so, but until the next update nothing is backed up.
function InitializeSetup: Boolean;
var
  There, Title: String;
  Its, Ours: Int64;
begin
  FirstInstall := not RegKeyExists(HKCU, '{#UninstallKey}');
  if not RegQueryStringValue(HKCU, '{#UninstallKey}', 'Inno Setup: App Path', Was) then
    Was := '';
  Was := RemoveBackslashUnlessRoot(Was);
  WasOld := (Was <> '') and RegQueryStringValue(HKCU, '{#UninstallKey}', 'DisplayName', Title) and
    (Pos('{#OldName} ', Title) = 1);
  Result := True;
  if RegQueryStringValue(HKCU, '{#UninstallKey}', 'DisplayVersion', There) and
     StrToVersion(There, Its) and StrToVersion('{#AppVersion}', Ours) and
     (ComparePackedVersion(Its, Ours) > 0) then
    Result := Say(
      'Spareshelf ' + There + ' is installed. This setup has {#AppVersion}, which is older.'#13#10#13#10 +
      'An older Spareshelf may not be able to use the settings of a newer one. ' +
      'It says so then, and backs nothing up until it is updated again.'#13#10#13#10 +
      'Install the older version anyway?',
      mbConfirmation, MB_YESNO or MB_DEFBUTTON2, IDNO) = IDYES;
end;

// Has the Spareshelf that runs quit as with Quit in its own menu: it says what it
// is doing, asks, and stops that cleanly. Closed by force, a restore stays half
// done and a cleanup leaves the storage unlocked. With nobody there it doesn't
// ask. False is somebody's No. A Spareshelf that gives no answer is left to what
// comes after this, which closes it as before. Not so a FileSync: the new files
// are not in its way, so it could go on running with everything taken from under it.
function QuitSpareshelf(const Exe: String): Boolean;
var
  How: String;
  Code: Integer;
begin
  Result := True;
  How := '--quit';
  if NobodyThere then
    How := '--quit-now';
  if not Exec(Exe, How, '', SW_SHOWNORMAL, ewWaitUntilTerminated, Code) then begin
    Log('Spareshelf could not be asked to quit: ' + SysErrorMessage(Code));
    Result := not WasOld;
  end
  else begin
    Log('Spareshelf was asked to quit, with the answer ' + IntToStr(Code));
    Result := (Code = 0) or (Code <> 1) and not WasOld;
  end;
end;

// By the Spareshelf that is about to be installed. The one that is there now may
// be too old to know the question, and would start instead.
function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  Result := '';
  if not CheckForMutexes('{#RunningMutex}') then
    Exit;
  try
    ExtractTemporaryFile('{#AppExeName}');
  except
    Log('Spareshelf could not be asked to quit: ' + GetExceptionMessage);
    Exit;
  end;
  Stopped := QuitSpareshelf(ExpandConstant('{tmp}\{#AppExeName}'));
  if Stopped then
    Exit;
  if WasOld then
    Result := '{#OldName} goes on running, so nothing was installed.'#13#10#13#10 +
      'Quit it in its menu beside the clock when it is done with what it is doing, and run this setup again.'
  else
    Result := 'Spareshelf goes on running, so nothing was installed.'#13#10#13#10 +
      'Run this setup again when Spareshelf is done with what it is doing.';
end;

// One that didn't quit is closed if it has a file in use that this setup replaces,
// and those from before are in another folder.
procedure RegisterExtraCloseApplicationsResources;
begin
  if Was <> '' then
  begin
    RegisterExtraCloseApplicationsResource(False, AddBackslash(Was) + '{#OldExeName}');
    RegisterExtraCloseApplicationsResource(False, AddBackslash(Was) + 'restic.exe');
  end;
end;

// Whoever calls the setup off after that, or has it fail, had Spareshelf closed by
// it, and nothing would be backed up until the next sign-in. So it is with an
// update that nobody sits in front of. It starts as at sign-in, without a window.
procedure DeinitializeSetup;
var
  Exe: String;
  Code: Integer;
begin
  if not Stopped then
    Exit;
  Exe := ExpandConstant('{app}\{#AppExeName}');
  if not FileExists(Exe) then // it was one by the old name, and is still there
    Exe := AddBackslash(Was) + '{#OldExeName}';
  if FileExists(Exe) and not Exec(Exe, '--startup', '', SW_SHOWNORMAL, ewNoWait, Code) then
    Log('Spareshelf could not be started again: ' + SysErrorMessage(Code));
end;

// Gone deletes a file, and reports whether it is not there any more. A program that
// has just ended, or a virus scanner, can keep it for a moment.
function Gone(const Name: String): Boolean;
var
  Turn: Integer;
begin
  for Turn := 1 to 10 do
  begin
    Result := not FileExists(Name) or DeleteFile(Name);
    if Result then
      Exit;
    Sleep(500);
  end;
end;

// MoveFrom does what is left of an update from the time when it was called
// FileSync. The new program takes over the settings, the passwords and the task
// that starts it at sign-in (--take-over). Then the old one goes: it would find
// none of that any more, and take this for a PC that was never set up. Whatever
// else somebody keeps in that folder stays, and so does the folder with it.
//
// Its program may be gone already, which a virus scanner sees to at times. All
// the rest is as much in need of it then.
procedure MoveFrom(const Old: String);
var
  Ours: array of String;
  I, Code: Integer;
begin
  if not WasOld and not FileExists(Old + '{#OldExeName}') then
    Exit;
  // A new program that does not start is no reason to take the old one away.
  if not Exec(ExpandConstant('{app}\{#AppExeName}'), '--take-over', '', SW_HIDE, ewWaitUntilTerminated, Code) then
  begin
    Log('Nothing was taken over, and FileSync is left as it is: ' + SysErrorMessage(Code));
    Exit;
  end;
  // It goes first. Windows deletes no program that runs, and one that does needs the others.
  if not Gone(Old + '{#OldExeName}') then
  begin
    Log('FileSync could not be deleted in ' + Old + ', and is left as it is');
    Exit;
  end;
  DeleteFile(ExpandConstant('{autoprograms}\{#OldName}.lnk'));
  DeleteFile(ExpandConstant('{autodesktop}\{#OldName}.lnk'));
  if CompareText(Old, ExpandConstant('{app}\')) = 0 then // the rest has been replaced
    Exit;
  SetArrayLength(Ours, 6);
  Ours[0] := 'restic.exe';
  Ours[1] := 'restic-LICENSE.txt';
  Ours[2] := 'LICENSE.txt';
  Ours[3] := 'THIRD-PARTY-LICENSES.txt';
  Ours[4] := 'unins000.exe';
  Ours[5] := 'unins000.dat';
  for I := 0 to GetArrayLength(Ours) - 1 do
    if not Gone(Old + Ours[I]) then
      Log('This could not be deleted: ' + Old + Ours[I]);
  RemoveDir(Old); // only if it is empty
end;

// Starting at sign-in is a task in Task Scheduler. The application registers it
// itself, so that this setup and the switch in its Settings cannot disagree
// about what it is.
procedure CurStepChanged(CurStep: TSetupStep);
var
  Exe: String;
  Code: Integer;
begin
  if CurStep <> ssPostInstall then
    Exit;
  if not NobodyThere then
    Stopped := False; // the last page offers to start it
  if Was <> '' then
    MoveFrom(AddBackslash(Was));
  if not FirstInstall then
    Exit;
  Exe := ExpandConstant('{app}\{#AppExeName}');
  if not WizardIsTaskSelected('autostart') then
    Exec(Exe, '--unregister-autostart', '', SW_HIDE, ewWaitUntilTerminated, Code)
  else if not Exec(Exe, '--register-autostart', '', SW_HIDE, ewWaitUntilTerminated, Code) or (Code <> 0) then
    Say(
      'Spareshelf is installed, but Windows refused to have it start when you sign in. ' +
      'Your files are only backed up while Spareshelf runs.'#13#10#13#10 +
      'There is a switch for it in Spareshelf''s Settings. If you turn it on there, it says what Windows has against it.',
      mbError, MB_OK, IDOK);
end;

// IsOurs reports whether a folder by the old name is from this program, by what is
// in it. Another program may keep its own under so plain a name. The program goes by
// the same before it takes a folder over (internal/home).
function IsOurs(const Dir: String): Boolean;
var
  Password: TFindRec;
  Settings: AnsiString;
begin
  Result := FileExists(Dir + '\logs\filesync.log') or FileExists(Dir + '\logs\filesync.log.1');
  if not Result and FindFirst(Dir + '\secrets\*.dpapi', Password) then
  begin
    FindClose(Password);
    Result := True;
  end;
  if not Result and LoadStringFromFile(Dir + '\config.json', Settings) then
    Result := FileExists(Dir + '\history.jsonl') or
      (Pos('"repos"', Settings) > 0) and (Pos('"sources"', Settings) > 0);
end;

// The settings, the run history, the passwords and what else Spareshelf keeps are
// outside {app}. Uninstalling leaves them: someone removing the program to
// install it anew should not also lose which folders they were backing up, and
// nothing here can tell the two apart. It is offered instead, and defaults to
// keeping them. Gone with them are the only copies of the passwords for whoever
// never saved a recovery sheet, and with those every backup, so the question
// has to say that much.
procedure OfferToDeleteData;
var
  Dirs: array of String;
  Found, Left: String;
  I, Turn: Integer;
begin
  SetArrayLength(Dirs, 6);
  Dirs[0] := ExpandConstant('{userappdata}\{#AppName}');    // the settings and the record of every run
  Dirs[1] := ExpandConstant('{localappdata}\{#AppName}');   // the passwords, the lists of what is stored, the log
  Dirs[2] := ExpandConstant('{userappdata}\{#AppExeName}'); // what WebView2 keeps for the window
  // The same by the old name, where Spareshelf could not take it over.
  Dirs[3] := ExpandConstant('{localappdata}\{#OldName}');
  Dirs[4] := ExpandConstant('{userappdata}\{#OldName}');
  Dirs[5] := ExpandConstant('{userappdata}\{#OldExeName}');
  if not IsOurs(Dirs[4]) then
    SetArrayLength(Dirs, 4);
  if not IsOurs(Dirs[3]) then
    Dirs[3] := '';
  Found := '';
  for I := 0 to GetArrayLength(Dirs) - 1 do
    if (Dirs[I] <> '') and DirExists(Dirs[I]) then
      Found := Found + #13#10 + Dirs[I];
  if Found = '' then
    Exit;
  if Say('Delete what Spareshelf has kept on this PC as well?'#13#10#13#10 +
         'These are your settings, the record of every run, the lists of what is stored, ' +
         'and the passwords that open your backups:'#13#10 + Found + #13#10#13#10 +
         'Your backups stay where they are either way. But without its password nobody can ' +
         'open one again. So choose No unless you have the recovery sheet of every storage, ' +
         'and not only on this PC.'#13#10#13#10 +
         'Choose No as well if you are going to install Spareshelf again.',
         mbConfirmation, MB_YESNO or MB_DEFBUTTON2, IDNO) <> IDYES then
    Exit;
  for Turn := 1 to 10 do
  begin
    Left := '';
    for I := 0 to GetArrayLength(Dirs) - 1 do
      if (Dirs[I] <> '') and DirExists(Dirs[I]) and not DelTree(Dirs[I], True, True, True) then
        Left := Left + #13#10 + Dirs[I];
    if Left = '' then
      Exit;
    Sleep(500); // WebView2 lets go of its files a little later than Spareshelf
  end;
  Say('Not all of it could be deleted, because another program is using it. This is left:'#13#10 + Left,
      mbError, MB_OK, IDOK);
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  case CurUninstallStep of
    usAppMutexCheck: // the first one after somebody has said that they want it removed
      if CheckForMutexes('{#RunningMutex}') and
         not QuitSpareshelf(ExpandConstant('{app}\{#AppExeName}')) then
      begin
        Say('Spareshelf goes on running, so it was not removed.', mbInformation, MB_OK, IDOK);
        Abort;
      end;
    usPostUninstall:
      if not NobodyThere then
        OfferToDeleteData; // else all of it stays
  end;
end;
