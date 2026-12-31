// Part of spareshelf.iss while try.ps1 tries it out. It stands in for whoever sits
// in front of the setup: what they would be told goes into the file TRIAL_LOG,
// and what they answer is in TRIAL_ANSWER, "yes" or "no". Without an answer there
// is nobody.

function NobodyThere: Boolean;
begin
  Result := GetEnv('TRIAL_ANSWER') = '';
end;

function Say(const Text: String; const Typ: TMsgBoxType; const Buttons, Answer: Integer): Integer;
var
  Line: String;
begin
  Line := Text;
  StringChangeEx(Line, #13#10, ' / ', True);
  SaveStringToFile(GetEnv('TRIAL_LOG'), 'SAID ' + Line + #13#10, True);
  if GetEnv('TRIAL_ANSWER') = 'yes' then
    Result := IDYES
  else if GetEnv('TRIAL_ANSWER') = 'no' then
    Result := IDNO
  else
    Result := Answer;
end;

// A trial takes place in a profile of its own, below TRIAL_HOME. Anywhere else
// it ends before it has touched anything.
function InTrial: Boolean;
var
  Home: String;
begin
  Home := Lowercase(GetEnv('TRIAL_HOME'));
  Result := (Home <> '') and
    (Pos(Home, Lowercase(ExpandConstant('{userappdata}'))) = 1) and
    (Pos(Home, Lowercase(ExpandConstant('{localappdata}'))) = 1) and
    (Pos(Home, Lowercase(ExpandConstant('{autodesktop}'))) = 1) and
    (Pos(Home, Lowercase(ExpandConstant('{autoprograms}'))) = 1);
end;

<event('InitializeSetup')>
function SetupIsInTrial: Boolean;
begin
  Result := InTrial;
end;

<event('InitializeUninstall')>
function UninstallIsInTrial: Boolean;
begin
  Result := InTrial;
end;
