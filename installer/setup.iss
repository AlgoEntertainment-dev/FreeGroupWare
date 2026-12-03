; ============================================================================
;  Windows インストーラ（Inno Setup 6 用）
;
;  ビルド方法（ふだんは tools\release.ps1 から作る。署名・中身の点検もそこで行う）:
;      iscc installer\setup.iss
;
;  製品名を変えるときは、コマンドラインから上書きできます:
;      iscc /DProductName="新しい名前" /DSetupName="NewName_Setup" installer\setup.iss
;
;  製品名をこのファイルへ直接書かないのは意図的です。
;  既定値は app\internal\branding\branding.json と揃えてください。
;
;  入れるもの・入れないもの:
;    - 入れる: gyomu.exe・利用者向けの README.txt・config.example.yaml・ライセンスの全文
;      （[Files] の一覧は tools\release.ps1 が照らし、圧縮する前の元のファイルを点検する）
;    - 入れない: 開発者向けの README.md・開発の手順・模擬の接続先・古い設定・試験用の鍵・業務の DB
;    - 業務データは Program Files に置かない（インストーラの「会社のデータの保存場所」で選ぶ。既定は %ProgramData% の下）
;  アプリは窓（黒い画面）を出さずに動き、動いているあいだは通知領域にアイコンを置く（app/cmd/gyomu/desktop.go）
;  サイレント（/SILENT・/VERYSILENT）では、確認の窓を出さずに進む。アンインストールでは業務データを残す。
; ============================================================================

#ifndef ProductName
  #define ProductName "Gyomu"
#endif
#ifndef SetupName
  #define SetupName "Gyomu_Setup"
#endif
#ifndef InstallDirName
  #define InstallDirName "Gyomu"
#endif
#ifndef AppVersion
  #define AppVersion "0.1.0"
#endif
#ifndef Publisher
  #define Publisher "未設定"
#endif
; 業務データの保存場所の既定の、%ProgramData% の下の部分（<会社>\<製品>\data。tools\release.ps1 が branding.json から渡す）
#ifndef DataRootSuffix
  #define DataRootSuffix "Gyomu\Gyomu\data"
#endif

; 技術識別子。製品名が変わっても変更しない。
#define ExeName "gyomu.exe"
#define DataDirName "Gyomu"
#define Port "8765"
; アプリとこのインストーラが Windows に登録したもの（ファイアウォールの規則・自動起動のタスク・利用者の Run）の名前の記録。
; 1 行に「種類<TAB>名前」（Run は「run<TAB>利用者の SID<TAB>名前」）。UTF-8（BOM つき）。
; アンインストールで、ここにある名前のものを消す（表示名を変えたあとに作ったものも残さない。app/internal/winenv/registry.go）
#define RegistrationsFile "os-registrations.txt"

[Setup]
AppId={{8F3C2A14-6B7D-4E52-9A31-D5C8E0F71B24}
AppName={#ProductName}
AppVersion={#AppVersion}
AppPublisher={#Publisher}
; 導入先の既定は %ProgramFiles%\<install_dir_name>（branding.json。例: AlgoEntertainment\製品名）。
; 前の版を入れてある PC では、前と同じ場所に入れる（UsePreviousAppDir の既定。業務データの場所とは別）
DefaultDirName={autopf}\{#InstallDirName}
DefaultGroupName={#ProductName}
DisableProgramGroupPage=yes
OutputDir=..\dist
OutputBaseFilename={#SetupName}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
; 64bit の Windows 10・11 のみを対象とする（LP・動作環境と同じ。それより前の Windows では導入を断る）
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
MinVersion=10.0
; %ProgramFiles% とファイアウォール設定に管理者権限が必要（入れるときだけ。アプリは通常の権限で動く）
PrivilegesRequired=admin
UninstallDisplayName={#ProductName}
UninstallDisplayIcon={app}\{#ExeName}
; 動いているアプリは、入れ替えの前に止める（Windows の再起動マネージャー）
CloseApplications=yes
; 入れたときの記録（%TEMP% の Setup Log。秘密は書かない）。サイレントのときの確かめに使う
SetupLogging=yes
; コード署名（tools/release.ps1 が、署名の指定があるときだけ /DSignToolName と /S で渡す）。
; インストーラとアンインストーラに署名する（tools\sign-file.ps1 が署名して、その場で確かめる）。
; gyomu.exe は、インストーラに入れる前に release.ps1 が署名してある
#ifdef SignToolName
SignTool={#SignToolName}
SignedUninstaller=yes
SignToolRetryCount=2
#endif

[Languages]
Name: "japanese"; MessagesFile: "compiler:Languages\Japanese.isl"

[CustomMessages]
japanese.CreateDesktopIcon=デスクトップにショートカットを作る
japanese.AutoStart=Windows にログオンしたときに自動で開始する（この利用者で、通常の権限で動かす）
japanese.OpenFirewall=社内LANからの接続を許可する（プライベートネットワークのみ）
japanese.LaunchApp={#ProductName} を起動する
japanese.FirewallNote=※ 社外からの接続は許可しません。VPN の接続元は、あとから「設定」の「接続設定」で許可できます。

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "追加で行うこと:"
Name: "autostart";   Description: "{cm:AutoStart}";        GroupDescription: "追加で行うこと:"
Name: "firewall";    Description: "{cm:OpenFirewall}";     GroupDescription: "追加で行うこと:"; Flags: unchecked

[InstallDelete]
; 前の版が入れていた、開発者向けの説明と開発の手順の文書（利用者向けの README.txt に替えた）
Type: files; Name: "{app}\README.md"
Type: files; Name: "{app}\docs\licenses.md"

[Files]
Source: "..\dist\{#ExeName}"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\config.example.yaml"; DestDir: "{commonappdata}\{#DataDirName}\config"; \
  DestName: "config.example.yaml"; Flags: ignoreversion
; 利用者向けの説明（開発の手順・模擬の接続先を含まない）
Source: "README.txt"; DestDir: "{app}"; Flags: ignoreversion isreadme
; 第三者のライセンスの全文（BSD・MIT・Apache-2.0 は配布物への同梱が必要）。無ければビルドを止める
; 作り方: tools\release.ps1 が作る
Source: "..\dist\THIRD_PARTY_NOTICES.txt"; DestDir: "{app}\docs"; Flags: ignoreversion
Source: "..\app\internal\assets\fonts\IPA_Font_License_Agreement_v1.0.txt"; DestDir: "{app}\docs"; Flags: ignoreversion
; このアプリ自身のライセンス（AGPL-3.0）の全文
Source: "..\LICENSE"; DestDir: "{app}\docs"; DestName: "LICENSE.txt"; Flags: ignoreversion

[Dirs]
; データは実行ファイルとは別に置く。入れ直し・入れ替えで巻き込まないため。
; ここ（技術の識別子の場所。製品名が変わっても動かない）には、設定・業務データの保存場所の記録・ログを置く。
; 業務データ（データベース・添付ファイル・共有資料・バックアップ）の保存場所は、インストーラの「会社のデータの保存場所」で選ぶ
; （既定は %ProgramData%\<会社>\<製品>\data。選ばなかったときは、はじめての起動でブラウザから選ぶ）。
; 前の版の業務データ（ここの data・backups）は、そのまま使い続ける。
; 権限は [Code] の SecureControlDir で、親の権限を引き継がないものにする
; （SYSTEM と Administrators はフル・アプリを動かす利用者は変更・Users には与えない）
Name: "{commonappdata}\{#DataDirName}"
Name: "{commonappdata}\{#DataDirName}\config"
Name: "{commonappdata}\{#DataDirName}\logs"

[Icons]
Name: "{group}\{#ProductName}"; Filename: "{app}\{#ExeName}"
Name: "{group}\{#ProductName} を開く（ブラウザ）"; Filename: "http://localhost:{#Port}"
Name: "{group}\{#ProductName} をアンインストール"; Filename: "{uninstallexe}"
Name: "{autodesktop}\{#ProductName}"; Filename: "{app}\{#ExeName}"; Tasks: desktopicon

[Run]
; ファイアウォールの規則と自動起動のタスクは [Code]（CurStepChanged）で作る（前の規則を消してから作る・タスクの利用者を明示する）。
; 導入後に起動する（窓は出さずに、ブラウザで開く）。
; runasoriginaluser: 管理者に昇格したまま起動すると、業務 DB が管理者の持ち物として作られ、
; ログオン時の自動起動（通常の権限）から書き込めなくなるため、導入した人の通常の権限で起動する。
Filename: "{app}\{#ExeName}"; Description: "{cm:LaunchApp}"; \
  Flags: nowait postinstall skipifsilent runasoriginaluser

[UninstallRun]
; 登録したものを取り消す（記録に無い、前の版が作ったものも、製品名の名前で消す）。データは残す。
Filename: "{sys}\netsh.exe"; \
  Parameters: "advfirewall firewall delete rule name=""{#ProductName}"""; \
  Flags: runhidden; RunOnceId: "DelFirewallRule"
Filename: "{sys}\schtasks.exe"; \
  Parameters: "/Delete /F /TN ""{#ProductName}"""; \
  Flags: runhidden; RunOnceId: "DelAutoStartTask"

[Code]
var
  { アプリを動かす利用者（インストーラを起動した人。管理者の資格情報で昇格する前の利用者）の SID。分からなければ空 }
  AppUserSid: String;
  { 「会社のデータの保存場所」の画面 }
  DataDirPage: TInputDirWizardPage;
  RestoreLaterBox: TNewCheckBox;
  RestoreLaterNote: TNewStaticText;
  { 確かめた保存場所（空なら、はじめての起動でブラウザから選ぶ）と、前に使っていたデータを引き継ぐか }
  DataDirChosen: String;
  DataDirUseExisting: Boolean;
  { 保存場所に決めた場所（最後の案内に出す。決めなかったら空） }
  DataDirSetResult: String;

function PowerShellExe(): String;
begin
  Result := ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe');
end;

{ OS へ渡す名前から、扱いに困る文字を取り除く（app/internal/winenv の sanitizeName と同じ決まり）。 }
function SafeName(const S: String): String;
var
  I: Integer;
  C: Char;
begin
  Result := '';
  for I := 1 to Length(S) do
  begin
    C := S[I];
    if (Ord(C) >= 32) and (Ord(C) <> 127) and (Pos(C, '"''\/|<>&%^`$') = 0) then
      Result := Result + C;
  end;
  Result := Trim(Result);
  if Result = '' then
    Result := 'gyomu';
  if Length(Result) > 96 then
    Result := Copy(Result, 1, 96);
end;

{ 記録から読んだ名前が、そのまま OS へ渡せる形か（書き換えられた記録で、ほかのものを消さないため）。 }
function IsSafeRecordedName(const S: String): Boolean;
begin
  Result := (S <> '') and (SafeName(S) = S);
end;

{ 利用者の SID の形か（S-1-5-21-… のローカル・ドメインの利用者と、S-1-12-1-… の Microsoft Entra の利用者）。 }
function IsUserSid(const S: String): Boolean;
var
  I: Integer;
begin
  Result := ((Pos('S-1-5-21-', S) = 1) or (Pos('S-1-12-1-', S) = 1)) and (Length(S) < 100);
  if Result then
    for I := 1 to Length(S) do
      if Pos(S[I], 'S0123456789-') = 0 then
      begin
        Result := False;
        Exit;
      end;
end;

{ PowerShell の単一引用符の文字列に入れる（' を '' にする）。 }
function PSQuote(S: String): String;
begin
  StringChangeEx(S, '''', '''''', True);
  Result := '''' + S + '''';
end;

{ 推測されにくい名前（一時のフォルダの名前・時刻・乱数）。 }
function UnguessableName(): String;
var
  I: Integer;
begin
  Result := ExtractFileName(ExpandConstant('{tmp}')) + '-' + GetDateTimeString('yyyymmddhhnnsszzz', #0, #0) + '-';
  for I := 1 to 16 do
    Result := Result + Copy('0123456789abcdef', Random(16) + 1, 1);
end;

{ アプリを動かす利用者（昇格する前の利用者）の SID を調べる。
  その利用者の権限で PowerShell を動かし、推測されにくい名前のファイルに自分の SID を書いてもらう
  （%ProgramData% では、ほかの利用者はそのファイルを書き換えられない）。分からなければ空。 }
function DetectAppUserSid(): String;
var
  F: String;
  Code: Integer;
  S: AnsiString;
begin
  Result := '';
  F := ExpandConstant('{commonappdata}\gyomu-setup-') + UnguessableName() + '.txt';
  if ExecAsOriginalUser(PowerShellExe(),
       '-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "[IO.File]::WriteAllText(' + PSQuote(F) +
       ', [Security.Principal.WindowsIdentity]::GetCurrent().User.Value)"',
       '', SW_HIDE, ewWaitUntilTerminated, Code) and (Code = 0) then
  begin
    if LoadStringFromFile(F, S) then
      Result := Trim(String(S));
  end;
  DeleteFile(F);
  if not IsUserSid(Result) then
  begin
    Log('アプリを動かす利用者が分かりませんでした（システムのアカウントで入れたときなど）: ' + Result);
    Result := '';
  end
  else
    Log('アプリを動かす利用者の SID: ' + Result);
end;

function RegistrationsPath(): String;
begin
  Result := ExpandConstant('{commonappdata}\{#DataDirName}\{#RegistrationsFile}');
end;

{ 登録したものの記録に 1 行を足す（同じ行は足さない。UTF-8・BOM つきで書き直す）。 }
procedure RecordRegistration(const Line: String);
var
  Lines: TArrayOfString;
  I, N: Integer;
begin
  if not LoadStringsFromFile(RegistrationsPath(), Lines) then
    SetArrayLength(Lines, 0);
  N := GetArrayLength(Lines);
  for I := 0 to N - 1 do
    if Lines[I] = Line then
      Exit;
  SetArrayLength(Lines, N + 1);
  Lines[N] := Line;
  if not SaveStringsToUTF8File(RegistrationsPath(), Lines, False) then
    Log('登録したものの記録を書けませんでした: ' + RegistrationsPath());
end;

{ %ProgramData%\Gyomu の権限: 親の権限を引き継がない。SYSTEM と Administrators はフル・アプリを動かす利用者は変更・Users には与えない。 }
procedure SecureControlDir();
var
  Dir: String;
  Code: Integer;
begin
  Dir := ExpandConstant('{commonappdata}\{#DataDirName}');
  if AppUserSid = '' then
  begin
    Log('アプリを動かす利用者が分からないため、' + Dir + ' の権限は変えませんでした（アプリが起動のときに確かめて、ログに出します）');
    Exit;
  end;
  if not Exec(ExpandConstant('{sys}\icacls.exe'),
       '"' + Dir + '" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F *' + AppUserSid + ':(OI)(CI)M /Q',
       '', SW_HIDE, ewWaitUntilTerminated, Code) or (Code <> 0) then
  begin
    Log('権限を変えられませんでした（icacls の終了コード ' + IntToStr(Code) + '）: ' + Dir);
    Exit;
  end;
  { 前の版で足された、ほかの利用者の許可（Users・Authenticated Users・Everyone）を取り除く }
  Exec(ExpandConstant('{sys}\icacls.exe'), '"' + Dir + '" /remove:g *S-1-5-32-545 *S-1-5-11 *S-1-1-0 /Q',
    '', SW_HIDE, ewWaitUntilTerminated, Code);
  Log('権限を絞りました: ' + Dir);
end;

{ ファイアウォールの規則: 前に作った同じ名前の規則を消してから作る（入れ直すたびに増えないように）。
  プライベートネットワークの、社内 LAN（LocalSubnet）からの、アプリのポートだけ。パブリックには決して開けない。
  VPN の接続元の範囲は、「設定」の「接続設定」で許可したときに、アプリがこの規則に足す }
procedure OpenFirewall();
var
  Name: String;
  Code: Integer;
begin
  Name := SafeName('{#ProductName}');
  Exec(ExpandConstant('{sys}\netsh.exe'), 'advfirewall firewall delete rule name="' + Name + '"',
    '', SW_HIDE, ewWaitUntilTerminated, Code);
  if Exec(ExpandConstant('{sys}\netsh.exe'),
       'advfirewall firewall add rule name="' + Name + '" dir=in action=allow protocol=TCP localport={#Port} remoteip=LocalSubnet profile=private',
       '', SW_HIDE, ewWaitUntilTerminated, Code) and (Code = 0) then
    RecordRegistration('firewall' + #9 + Name)
  else
    Log('ファイアウォールの規則を作れませんでした（netsh の終了コード ' + IntToStr(Code) + '）');
end;

{ 自動起動: アプリを動かす利用者（明示する）のログオンで、通常の権限（Limited）で起動するタスク。
  パスワードは保存しない（その利用者がログオンしているときだけ動く Interactive）。実行の時間の上限は無し。
  -background: ログオンのたびにブラウザを開かない（通知領域のアイコンだけ置く） }
procedure RegisterAutostartTask();
var
  Name, Cmd: String;
  Code: Integer;
begin
  if AppUserSid = '' then
  begin
    Log('アプリを動かす利用者が分からないため、自動起動のタスクを作りませんでした（「設定」の「接続設定」から設定できます）');
    Exit;
  end;
  Name := SafeName('{#ProductName}');
  Cmd := '-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "' +
    '$ErrorActionPreference=''Stop'';' +
    '$u=(New-Object System.Security.Principal.SecurityIdentifier(' + PSQuote(AppUserSid) + ')).Translate([System.Security.Principal.NTAccount]).Value;' +
    '$a=New-ScheduledTaskAction -Execute ' + PSQuote(ExpandConstant('{app}\{#ExeName}')) + ' -Argument ''-background'';' +
    '$t=New-ScheduledTaskTrigger -AtLogOn -User $u;' +
    '$p=New-ScheduledTaskPrincipal -UserId $u -LogonType Interactive -RunLevel Limited;' +
    '$s=New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([TimeSpan]::Zero);' +
    'Register-ScheduledTask -TaskName ' + PSQuote(Name) + ' -Action $a -Trigger $t -Principal $p -Settings $s -Force | Out-Null"';
  if Exec(PowerShellExe(), Cmd, '', SW_HIDE, ewWaitUntilTerminated, Code) and (Code = 0) then
    RecordRegistration('task' + #9 + Name)
  else
    Log('自動起動のタスクを作れませんでした（終了コード ' + IntToStr(Code) + '）');
end;

{ 記録にある、アプリとインストーラが登録したもの（規則・タスク・利用者の Run）を消す。消し終えたら記録を消す。 }
procedure RemoveRegisteredOSObjects();
var
  Lines: TArrayOfString;
  I, P, Code: Integer;
  Kind, Rest, Sid, Name: String;
begin
  if not LoadStringsFromFile(RegistrationsPath(), Lines) then
    Exit;
  for I := 0 to GetArrayLength(Lines) - 1 do
  begin
    Rest := Lines[I];
    { 先頭の BOM（U+FEFF）が残っていれば外す }
    if (Length(Rest) > 0) and (Ord(Rest[1]) = $FEFF) then
      Delete(Rest, 1, 1);
    P := Pos(#9, Rest);
    if P = 0 then
      Continue;
    Kind := Copy(Rest, 1, P - 1);
    Name := Copy(Rest, P + 1, Length(Rest));
    if Kind = 'run' then
    begin
      P := Pos(#9, Name);
      if P = 0 then
        Continue;
      Sid := Copy(Name, 1, P - 1);
      Name := Copy(Name, P + 1, Length(Name));
      if (not IsUserSid(Sid)) or (not IsSafeRecordedName(Name)) then
        Continue;
      Exec(ExpandConstant('{sys}\reg.exe'), 'delete "HKU\' + Sid + '\Software\Microsoft\Windows\CurrentVersion\Run" /v "' + Name + '" /f',
        '', SW_HIDE, ewWaitUntilTerminated, Code);
    end
    else if not IsSafeRecordedName(Name) then
      Continue
    else if Kind = 'firewall' then
      Exec(ExpandConstant('{sys}\netsh.exe'), 'advfirewall firewall delete rule name="' + Name + '"', '', SW_HIDE, ewWaitUntilTerminated, Code)
    else if Kind = 'task' then
      Exec(ExpandConstant('{sys}\schtasks.exe'), '/Delete /F /TN "' + Name + '"', '', SW_HIDE, ewWaitUntilTerminated, Code);
    Log('登録を取り消しました: ' + Kind + ' ' + Name);
  end;
  DeleteFile(RegistrationsPath());
end;

{ 業務データの保存場所（アプリが記録した data-location.txt の 1 行目。UTF-8・BOM つき）。無ければ空。 }
function RecordedDataRoot(): String;
var
  Lines: TArrayOfString;
  S: String;
begin
  Result := '';
  if LoadStringsFromFile(ExpandConstant('{commonappdata}\{#DataDirName}\data-location.txt'), Lines) then
  begin
    if GetArrayLength(Lines) > 0 then
    begin
      S := Lines[0];
      { 先頭の BOM（U+FEFF）が残っていれば外す }
      if (Length(S) > 0) and (Ord(S[1]) = $FEFF) then
        Delete(S, 1, 1);
      Result := Trim(S);
    end;
  end;
end;

{ アンインストール: 「プログラムだけ削除」（既定）と「業務データも削除」を分ける。
  登録したもの（規則・タスク・Run）は、どちらでも取り消す（プログラムのファイルを消す前に）。
  業務データを消すかは、画面があるときだけ尋ねる。既定では残す（入れ直したら、そのまま続きから使える）。
  サイレント（/SILENT・/VERYSILENT）のときは尋ねずに残す。
  消すときは対象のパスを示して 2 回確かめる。消すのは、アプリの目印（data-location.json）がある保存場所だけ
  （記録が壊れていても、ほかのフォルダは消さない）。 }
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  ControlPath, DataRoot, Msg: String;
  HasData: Boolean;
begin
  if CurUninstallStep = usUninstall then
    RemoveRegisteredOSObjects();
  if CurUninstallStep = usPostUninstall then
  begin
    if UninstallSilent then
    begin
      Log('サイレントのアンインストールのため、業務データと設定は残しました');
      Exit;
    end;
    ControlPath := ExpandConstant('{commonappdata}\{#DataDirName}');
    DataRoot := RecordedDataRoot();
    HasData := (DataRoot <> '') and (Length(DataRoot) > 3) and
      FileExists(AddBackslash(DataRoot) + 'data-location.json');
    if (not HasData) and (not DirExists(ControlPath)) then
      Exit;

    Msg := 'プログラムは取り除きました。' + #13#10 + #13#10 +
      '業務データ（データベース・添付ファイル・共有資料・バックアップ）と設定も削除しますか？' + #13#10 + #13#10;
    if HasData then
    begin
      Msg := Msg + '業務データの保存場所: ' + DataRoot + #13#10;
      if (CompareText(DataRoot, ControlPath) <> 0) and DirExists(ControlPath) then
        Msg := Msg + '設定と記録の場所: ' + ControlPath + #13#10;
    end
    else
    begin
      if DataRoot <> '' then
        Msg := Msg + '（記録された業務データの保存場所 ' + DataRoot + ' は見つからないため、消しません）' + #13#10;
      Msg := Msg + '保存場所: ' + ControlPath + #13#10;
    end;
    Msg := Msg + #13#10 +
      '「いいえ」を選ぶとデータは残ります（プログラムだけを取り除いた状態）。' + #13#10 +
      'あとで入れ直したときに、そのまま続きから使えます。' + #13#10 + #13#10 +
      '※「はい」を選ぶと元に戻せません。';

    if MsgBox(Msg, mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES then
    begin
      if MsgBox(
           'もう一度確認します。' + #13#10 + #13#10 +
           'すべての業務データを削除します。この操作は取り消せません。' + #13#10 +
           '削除する場所: ' + DataRoot + #13#10 +
           '本当によろしいですか？',
           mbError, MB_YESNO or MB_DEFBUTTON2) = IDYES then
      begin
        if HasData then
        begin
          DelTree(DataRoot, True, True, True);
          { 空になった上のフォルダ（<会社>\<製品>）も片付ける。中に何か残っていれば消えない }
          RemoveDir(ExtractFileDir(DataRoot));
          RemoveDir(ExtractFileDir(ExtractFileDir(DataRoot)));
        end;
        if DirExists(ControlPath) then
          DelTree(ControlPath, True, True, True);
      end;
    end;
  end;
end;

{ 会社のデータの保存場所が、もう決まっているか（入れ替え・入れ直し。記録か、前の版の置き場がある）。 }
function DataDirDecided(): Boolean;
var
  Ctl: String;
begin
  Ctl := ExpandConstant('{commonappdata}\{#DataDirName}');
  Result := FileExists(Ctl + '\storage.json') or FileExists(Ctl + '\data\gyomu.db');
end;

{ アプリの指示（-check-data-dir・-set-data-dir）の結果のファイルを読む（1 行目: 整えた場所・2 行目から: 利用者に見せる文）。 }
procedure ReadDataDirResult(const F: String; var Path, Msg: String);
var
  Lines: TArrayOfString;
  I: Integer;
  S: String;
begin
  Path := '';
  Msg := '';
  if not LoadStringsFromFile(F, Lines) then
    Exit;
  for I := 0 to GetArrayLength(Lines) - 1 do
  begin
    S := Lines[I];
    { 先頭の BOM（U+FEFF）が残っていれば外す }
    if (I = 0) and (Length(S) > 0) and (Ord(S[1]) = $FEFF) then
      Delete(S, 1, 1);
    if I = 0 then
      Path := Trim(S)
    else if Trim(S) <> '' then
    begin
      if Msg <> '' then
        Msg := Msg + #13#10;
      Msg := Msg + S;
    end;
  end;
end;

procedure RestoreLaterClick(Sender: TObject);
begin
  DataDirPage.Edits[0].Enabled := not RestoreLaterBox.Checked;
  DataDirPage.Buttons[0].Enabled := not RestoreLaterBox.Checked;
end;

{ 「会社のデータの保存場所」の画面を作る（インストール先の画面のあと）。 }
procedure InitializeWizard();
begin
  DataDirPage := CreateInputDirPage(wpSelectDir,
    '会社のデータの保存場所',
    '会社のデータ（データベース・添付ファイル・共有資料・バックアップ）を置くフォルダを選んでください。',
    'このパソコンの内蔵ドライブの、新しいフォルダか空のフォルダを選びます（無いフォルダは作ります）。' + #13#10 +
    'OneDrive・ネットワークドライブ・共有フォルダ・USB メモリなどの取り外せるドライブは使えません。' + #13#10 +
    '前に使っていたデータのフォルダを選ぶと、そのデータを引き継げます。',
    False, '');
  DataDirPage.Add('保存場所:');
  DataDirPage.Values[0] := ExpandConstant('{commonappdata}\{#DataRootSuffix}');
  RestoreLaterBox := TNewCheckBox.Create(DataDirPage);
  RestoreLaterBox.Parent := DataDirPage.Surface;
  RestoreLaterBox.Left := 0;
  RestoreLaterBox.Top := DataDirPage.Edits[0].Top + DataDirPage.Edits[0].Height + ScaleY(24);
  RestoreLaterBox.Width := DataDirPage.SurfaceWidth;
  RestoreLaterBox.Height := ScaleY(17);
  RestoreLaterBox.Caption := '別のパソコンで作ったバックアップから始める';
  RestoreLaterBox.OnClick := @RestoreLaterClick;
  RestoreLaterNote := TNewStaticText.Create(DataDirPage);
  RestoreLaterNote.Parent := DataDirPage.Surface;
  RestoreLaterNote.Left := ScaleX(18);
  RestoreLaterNote.Top := RestoreLaterBox.Top + RestoreLaterBox.Height + ScaleY(4);
  RestoreLaterNote.Width := DataDirPage.SurfaceWidth - ScaleX(18);
  RestoreLaterNote.AutoSize := False;
  RestoreLaterNote.WordWrap := True;
  RestoreLaterNote.Height := ScaleY(32);
  RestoreLaterNote.Caption := '保存場所と、戻すバックアップは、インストールのあとにブラウザで選びます。';
end;

{ 保存場所がもう決まっていれば（入れ替え）、「会社のデータの保存場所」の画面を出さない。 }
function ShouldSkipPage(PageID: Integer): Boolean;
begin
  Result := (DataDirPage <> nil) and (PageID = DataDirPage.ID) and DataDirDecided();
end;

{ 「次へ」: 選んだ場所を、アプリと同じ決まりで確かめる（アプリを一時の場所に出して -check-data-dir で調べる。何も残さない）。 }
function NextButtonClick(CurPageID: Integer): Boolean;
var
  Dir, F, Path, Msg: String;
  Code: Integer;
begin
  Result := True;
  if (DataDirPage = nil) or (CurPageID <> DataDirPage.ID) or WizardSilent then
    Exit;
  DataDirChosen := '';
  DataDirUseExisting := False;
  if RestoreLaterBox.Checked then
    Exit;
  Dir := RemoveBackslash(Trim(DataDirPage.Values[0]));
  if Dir = '' then
  begin
    MsgBox('保存場所のフォルダを選んでください。', mbError, MB_OK);
    Result := False;
    Exit;
  end;
  ExtractTemporaryFile('{#ExeName}');
  F := ExpandConstant('{tmp}\data-dir-check.txt');
  DeleteFile(F);
  if not Exec(ExpandConstant('{tmp}\{#ExeName}'), '-check-data-dir "' + Dir + '" -result "' + F + '"', '',
       SW_HIDE, ewWaitUntilTerminated, Code) then
  begin
    MsgBox('保存場所を確かめられませんでした（' + SysErrorMessage(Code) + '）。', mbError, MB_OK);
    Result := False;
    Exit;
  end;
  ReadDataDirResult(F, Path, Msg);
  DeleteFile(F);
  if Path = '' then
    Path := Dir;
  case Code of
    0:
      DataDirChosen := Path;
    10:
      if MsgBox('選んだフォルダには、前に使っていた会社のデータがあります。' + #13#10 + Path + #13#10 + #13#10 +
           'このデータを引き継いで使いますか？' + #13#10 +
           '（「いいえ」を選ぶと、別のフォルダを選び直せます）', mbConfirmation, MB_YESNO) = IDYES then
      begin
        DataDirChosen := Path;
        DataDirUseExisting := True;
      end
      else
        Result := False;
  else
    begin
      if Msg = '' then
        Msg := '（理由を読めませんでした。終了コード ' + IntToStr(Code) + '）';
      MsgBox('この場所は、会社のデータの保存場所に使えません。' + #13#10 + #13#10 + Msg, mbError, MB_OK);
      Result := False;
    end;
  end;
end;

{ 選んだ場所を、保存場所に決める（アプリの -set-data-dir。アプリを動かす利用者の権限で行い、作ったフォルダの権限をその利用者に合わせる）。 }
procedure SetDataDir();
var
  F, Params, Path, Msg: String;
  Code: Integer;
begin
  if AppUserSid = '' then
  begin
    Log('アプリを動かす利用者が分からないため、会社のデータの保存場所は、はじめての起動で選びます');
    Exit;
  end;
  F := ExpandConstant('{commonappdata}\{#DataDirName}\setup-data-dir-') + UnguessableName() + '.txt';
  Params := '-set-data-dir "' + DataDirChosen + '"';
  if DataDirUseExisting then
    Params := Params + ' -use-existing';
  Params := Params + ' -result "' + F + '"';
  Code := -1;
  if ExecAsOriginalUser(ExpandConstant('{app}\{#ExeName}'), Params, '', SW_HIDE, ewWaitUntilTerminated, Code) and (Code = 0) then
  begin
    ReadDataDirResult(F, Path, Msg);
    if Path = '' then
      Path := DataDirChosen;
    DataDirSetResult := Path;
    Log('会社のデータの保存場所を決めました: ' + Path);
  end
  else
  begin
    ReadDataDirResult(F, Path, Msg);
    Log('会社のデータの保存場所を決められませんでした（終了コード ' + IntToStr(Code) + '）: ' + Msg);
    if not WizardSilent then
      MsgBox('会社のデータの保存場所を決められませんでした。' + #13#10 + #13#10 + Msg + #13#10 + #13#10 +
        'アプリを起動すると、ブラウザで保存場所を選ぶ画面が出ます。そこで決めてください。', mbError, MB_OK);
  end;
  DeleteFile(F);
end;

{ 導入前の確認。使い方の要点を先に伝える。 }
function InitializeSetup(): Boolean;
begin
  Result := True;
end;

procedure CurStepChanged(CurStep: TSetupStep);
var
  Msg: String;
begin
  if CurStep = ssPostInstall then
  begin
    AppUserSid := DetectAppUserSid();
    SecureControlDir();
    if WizardIsTaskSelected('firewall') then
      OpenFirewall();
    if WizardIsTaskSelected('autostart') then
      RegisterAutostartTask();
    { 会社のデータの保存場所（「会社のデータの保存場所」の画面で選んだもの） }
    if (DataDirChosen <> '') and (not DataDirDecided()) then
      SetDataDir();
    { 初回の案内。ブラウザで開くアドレスを明示する。サイレントのときは出さない（止まらないように） }
    if not WizardSilent then
    begin
      Msg := '導入が完了しました。' + #13#10 + #13#10;
      if DataDirSetResult <> '' then
        Msg := Msg + '会社のデータの保存場所: ' + DataDirSetResult + #13#10 + #13#10;
      Msg := Msg +
        '【使いはじめかた】' + #13#10 +
        '1. アプリを起動すると、ブラウザで http://localhost:{#Port} が開きます。' + #13#10 +
        '   黒い窓は出ません。動いているあいだは、タスクバーの右下（通知領域）にアイコンが出ます。' + #13#10;
      if DataDirSetResult <> '' then
        Msg := Msg + '2. 画面の案内にしたがって、はじめの設定（会社の情報・管理者）をします。' + #13#10 + #13#10
      else
        Msg := Msg + '2. 画面の案内にしたがって、会社のデータの保存場所（バックアップから始めるときは、そのバックアップ）を選び、はじめの設定（会社の情報・管理者）をします。' + #13#10 + #13#10;
      Msg := Msg +
        '【止めるとき・起動し直すとき】' + #13#10 +
        '通知領域のアイコンを右クリックして、「終了する」か「起動し直す」を選びます。' + #13#10 +
        '（アイコンが見えないときは、通知領域の「^」を押すと出ます）' + #13#10 + #13#10 +
        '【ほかのパソコンから使う場合】' + #13#10 +
        '起動後、「設定」の「接続設定」で社内LANへの公開を有効にしてください。' + #13#10 +
        '※ 社外からは接続できません。';
      MsgBox(Msg, mbInformation, MB_OK);
    end;
  end;
end;
