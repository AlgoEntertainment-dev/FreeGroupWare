<#
.SYNOPSIS
  無償のローカル版の配布物（インストーラ・実行ファイル・ライセンスの全文・記録）を作る。

.DESCRIPTION
  順番: 関所（引数・コミット・発行元・証明書）→ 画面（npm run build）→ gyomu.exe
        → ライセンスの全文 → gyomu.exe の署名と検証（署名するときだけ）→ 中身の点検（インストーラに入れる、圧縮する前の元のファイル）
        → インストーラ（署名するときは、インストーラとアンインストーラも署名）→ インストーラの署名の検証
        → SHA-256 → 記録（BUILD_INFO.txt・SHA256SUMS.txt）

  作り方は 3 つ:
    （指定なし）          署名なしの配布物。コード署名の証明書が無くても作れる。記録（BUILD_INFO.txt）に「未署名」と書く。
                          Windows の SmartScreen の確認画面が出ることがある
    -Official             コード署名つきの配布物。次のどれか 1 つでもあれば止める（exit 1）:
                          コミットしていない変更・発行元（branding.json の publisher）が空・コード署名の引数が揃っていない・
                          試験の署名の指定・署名の検証の失敗（Valid でない・署名者の拇印や組織名が違う・タイムスタンプが無い）
    -TestSignPfx <pfx>    試験の証明書での署名（パスワードは環境変数 GYOMU_TEST_SIGN_PFX_PASSWORD）。記録に「試験の署名・配布禁止」
                          と書く。-Official とは同時に使えない。署名の仕組みを確かめるためだけに使う

  - コード署名の引数は揃いで必須: -SignToolPath・（-SignCertThumbprint か -TestSignPfx）・-TimestampUrl。一部だけなら止める
  - 署名する証明書は、証明書ストアの証明書（ハードウェアの鍵を含む）を拇印で選ぶ。証明書の組織名（O=）は発行元と同じであること
  - 配布物には、試験用のアカウント・秘密・試験の DB・開発の手順を入れない
    （インストーラに入れる元のファイルを、圧縮する前に調べる。見つかれば止める）

.EXAMPLE
  署名なし:   powershell -ExecutionPolicy Bypass -File tools\release.ps1 -Version 0.2.0
  署名つき:   tools\release.ps1 -Version 0.2.0 -Official `
                -SignToolPath "…\signtool.exe" -SignCertThumbprint "…" -TimestampUrl http://timestamp.digicert.com
  試験署名:   $env:GYOMU_TEST_SIGN_PFX_PASSWORD = "…"; tools\release.ps1 -Version 0.2.0 -AllowDirty `
                -SignToolPath "…\signtool.exe" -TestSignPfx C:\試験\test-sign.pfx -TimestampUrl http://timestamp.digicert.com
#>
param(
  [Parameter(Mandatory = $true)][ValidatePattern('^\d+\.\d+\.\d+$')][string]$Version,
  [switch]$Official,
  [switch]$AllowDirty,
  [string]$SignToolPath = "",
  [string]$SignCertThumbprint = "",
  [string]$TestSignPfx = "",
  [string]$TimestampUrl = ""
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$dist = Join-Path $root "dist"
$utf8 = New-Object System.Text.UTF8Encoding($false)
# go の日本語の出力を読むため（窓の無いところで動かしたときは変えられないので、そのまま進む）
try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch { }
. (Join-Path $PSScriptRoot "codesign.ps1")

function Step([string]$m) { Write-Host ""; Write-Host "== $m" -ForegroundColor Cyan }
function Fail([string]$m) {
  Clear-CodeSignEnv
  Write-Host "失敗: $(Hide-Secret $m)" -ForegroundColor Red
  exit 1
}
function Find-Tool([string]$name, [string[]]$candidates) {
  $c = Get-Command $name -ErrorAction SilentlyContinue
  if ($c) { return $c.Source }
  foreach ($p in $candidates) { if (Test-Path $p) { return $p } }
  return $null
}

$modeLabel = if ($Official) { "コード署名つきの配布物" } elseif ($TestSignPfx) { "試験の署名（配布禁止）" } else { "署名なしの配布物" }

# ------------------------------------------------------------------ 関所 1: 引数
Step "作り方を確かめます（$modeLabel）"
if ($Official -and $TestSignPfx) { Fail "-Official と -TestSignPfx は同時に使えません（試験の証明書で署名したものを、署名つきの配布物にしない）" }
if ($Official -and $AllowDirty) { Fail "-Official と -AllowDirty は同時に使えません（署名つきの配布物は、コミットした内容からだけ作る）" }
if ($SignCertThumbprint -and $TestSignPfx) { Fail "-SignCertThumbprint（正式の証明書）と -TestSignPfx（試験の証明書）は、どちらか一方だけにしてください" }
$signing = $false
if ($SignToolPath -or $SignCertThumbprint -or $TestSignPfx -or $TimestampUrl) {
  if (-not $SignToolPath -or -not $TimestampUrl -or -not ($SignCertThumbprint -or $TestSignPfx)) {
    Fail "コード署名の引数は揃いで指定してください（-SignToolPath・-SignCertThumbprint か -TestSignPfx・-TimestampUrl）。一部だけでは未署名のまま作ることになるため止めます"
  }
  $signing = $true
}
if ($Official -and -not $signing) { Fail "コード署名つきの配布物（-Official）には、コード署名（-SignToolPath・-SignCertThumbprint・-TimestampUrl）が要ります" }

$go = Find-Tool "go.exe" @("$env:LOCALAPPDATA\Programs\Go\bin\go.exe", "$env:ProgramFiles\Go\bin\go.exe")
$npm = Find-Tool "npm.cmd" @("$env:ProgramFiles\nodejs\npm.cmd")
$iscc = Find-Tool "ISCC.exe" @("$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe", "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe", "$env:ProgramFiles\Inno Setup 6\ISCC.exe")
if (-not $go) { Fail "Go が見つかりません" }
if (-not $npm) { Fail "Node.js（npm）が見つかりません" }
if (-not $iscc) { Fail "Inno Setup 6（ISCC.exe）が見つかりません" }

# ------------------------------------------------------------------ 関所 2: コミット
Step "コミットを確かめます"
Push-Location $root
try {
  $commit = (& git rev-parse HEAD).Trim()
  $short = (& git rev-parse --short=7 HEAD).Trim()
  $branch = (& git rev-parse --abbrev-ref HEAD).Trim()
  $commitDate = (& git log -1 --format=%ci HEAD).Trim()
  # ビルドのたびに書き換わる追跡中のファイル（tsconfig.tsbuildinfo）は数えない
  $dirty = @(& git status --porcelain | Where-Object { $_ -and $_ -notmatch 'tsconfig\.tsbuildinfo$' })
} finally { Pop-Location }
if ($dirty.Count -gt 0) {
  if ($Official) { Fail "コミットしていない変更があります（$($dirty.Count) 件）。署名つきの配布物は、コミットした内容からだけ作ります" }
  if (-not $AllowDirty) { Fail "コミットしていない変更があります（$($dirty.Count) 件）。コミットしてから作り直してください（確認用に作るときは -AllowDirty）" }
}
$fullVersion = "$Version+$short"
Write-Host "   版: $fullVersion（$branch・$commitDate）"

# ------------------------------------------------------------------ 関所 3: 製品名・発行元
# blockers は「配布しない理由」、cautions は「配布してよいが、利用者に影響する注意」
$brand = Get-Content (Join-Path $root "app\internal\branding\branding.json") -Raw -Encoding UTF8 | ConvertFrom-Json
$productName = [string]$brand.display_name
$setupName = [string]$brand.setup_name
$installDir = [string]$brand.install_dir_name
$publisher = [string]$brand.publisher
# 業務データの保存場所の既定（%ProgramData% の下の <会社>\<製品>\data。アプリの config.NewDataRootSuffix と同じ決め）
$vendorDir = if ([string]$brand.vendor_dir_name) { [string]$brand.vendor_dir_name } else { "Gyomu" }
$productDir = if ([string]$brand.product_dir_name) { [string]$brand.product_dir_name } else { "Gyomu" }
$dataRootSuffix = "$vendorDir\$productDir\data"
$blockers = New-Object System.Collections.Generic.List[string]
$cautions = New-Object System.Collections.Generic.List[string]
if (-not $productName -or -not $setupName -or -not $installDir) { Fail "branding.json の display_name・setup_name・install_dir_name を確かめてください" }
if ($publisher -match "['""]") { Fail "発行元（branding.json の publisher）に引用符は使えません" }
if (-not $publisher) {
  if ($Official) { Fail "発行元（branding.json の publisher）が空です。コード署名つきの配布物には、コード署名の証明書の組織名と同じ発行元が要ります" }
  $cautions.Add("発行元（branding.json の publisher）が空です。インストーラの発行元は「未設定」になります")
  $publisherShown = "未設定"
} else { $publisherShown = $publisher }
if ($dirty.Count -gt 0) { $blockers.Add("コミットしていない変更があるまま作りました（確認用。配布しない）") }

# ------------------------------------------------------------------ 関所 4: コード署名の証明書
$signCfg = $null
$expectThumb = ""
$expectPublisher = ""
if ($signing) {
  Step "コード署名の証明書を確かめます"
  if (-not (Test-Path -LiteralPath $SignToolPath -PathType Leaf)) { Fail "SignTool が見つかりません: $SignToolPath" }
  if ($TimestampUrl -notmatch '^https?://[A-Za-z0-9.-]+(:\d+)?(/\S*)?$') { Fail "-TimestampUrl は、RFC 3161 のタイムスタンプの URL（http:// か https://）にしてください" }
  if ($TestSignPfx) {
    if (-not (Test-Path -LiteralPath $TestSignPfx -PathType Leaf)) { Fail "試験の証明書（PFX）が見つかりません: $TestSignPfx" }
    try { $cert = Get-TestPfxCertificate (Resolve-Path -LiteralPath $TestSignPfx).Path } catch { Fail $_.Exception.Message }
    $p = Test-CodeSigningCertificate $cert
    if ($p) { Fail "試験の証明書: $p" }
    $expectThumb = ([string]$cert.Thumbprint).ToUpperInvariant()
    $expectPublisher = Get-SubjectOrganization $cert.Subject
    $signCfg = New-CodeSignConfig -SignTool $SignToolPath -Mode pfx -Pfx (Resolve-Path -LiteralPath $TestSignPfx).Path `
      -TimestampUrl $TimestampUrl -ExpectedThumbprint $expectThumb -ExpectedPublisher $expectPublisher
    Write-Host "   試験の証明書: 拇印 $expectThumb・$($cert.Subject)（配布しない。どこにも信頼させない）"
    $blockers.Add("試験の証明書で署名しました（試験の署名・配布禁止）")
  } else {
    $expectThumb = ConvertTo-Thumbprint $SignCertThumbprint
    if (-not $expectThumb) { Fail "-SignCertThumbprint は、証明書の拇印（16 進の 40 文字）にしてください" }
    $cert = Get-StoreCertificate $expectThumb
    if (-not $cert) { Fail "拇印 $expectThumb の証明書が、証明書ストア（現在の利用者か、この PC の「個人」）にありません" }
    $p = Test-CodeSigningCertificate $cert
    if ($p) { Fail "コード署名の証明書: $p" }
    if (-not $cert.HasPrivateKey) { Fail "コード署名の証明書の秘密鍵が見つかりません（ハードウェアの鍵を差してあるか確かめてください）" }
    $certOrg = Get-SubjectOrganization $cert.Subject
    if ($publisher -and $certOrg -ne $publisher) { Fail "証明書の組織名（O=$certOrg）が、発行元（branding.json の publisher: $publisher）と違います" }
    $expectPublisher = if ($publisher) { $publisher } else { $certOrg }
    # 証明書ストアの証明書は、正式の証明書として確かめる（Valid と signtool verify /pa /tw まで。試験の証明書はここで使わない）
    $signCfg = New-CodeSignConfig -SignTool $SignToolPath -Mode store -Thumbprint $expectThumb `
      -TimestampUrl $TimestampUrl -ExpectedThumbprint $expectThumb -ExpectedPublisher $expectPublisher -Official
    Write-Host "   証明書: 拇印 $expectThumb・組織名 $certOrg・期限 $($cert.NotAfter.ToString('yyyy-MM-dd'))"
  }
}

New-Item -ItemType Directory -Force $dist | Out-Null
# 前の配布物を残さない（別の版の exe が混ざらないように）
foreach ($old in @("gyomu.exe", "THIRD_PARTY_NOTICES.txt", "$setupName.exe", "BUILD_INFO.txt", "SHA256SUMS.txt", ".version")) {
  $p = Join-Path $dist $old
  if (Test-Path $p) { Remove-Item -Force $p }
}

# ------------------------------------------------------------------ 画面・実行ファイル
Step "画面を作ります"
Push-Location (Join-Path $root "app\web")
try { & $npm run build; if ($LASTEXITCODE -ne 0) { Fail "画面を作れませんでした" } } finally { Pop-Location }

Step "gyomu.exe を作ります"
Push-Location (Join-Path $root "app")
try {
  # -H=windowsgui: 起動しても黒い画面（コンソール）を出さない。動いているあいだは通知領域にアイコンを置く（cmd/gyomu/desktop.go）
  $ld = "-s -w -H=windowsgui -X main.version=$fullVersion"
  & $go build -trimpath -ldflags $ld -o (Join-Path $dist "gyomu.exe") ./cmd/gyomu
  if ($LASTEXITCODE -ne 0) { Fail "gyomu.exe を作れませんでした" }
  & $go run ./cmd/notices -o (Join-Path $dist "THIRD_PARTY_NOTICES.txt")
  if ($LASTEXITCODE -ne 0) { Fail "ライセンスの全文を作れませんでした" }
} finally { Pop-Location }
# gyomu.exe は窓なしの exe のため、PowerShell の & では出力を受け取れない。標準出力をファイルにつないで読む
$verOut = Join-Path $dist ".version-check"
$vp = Start-Process -FilePath (Join-Path $dist "gyomu.exe") -ArgumentList "-version" -Wait -PassThru -NoNewWindow -RedirectStandardOutput $verOut
$reported = if (Test-Path $verOut) { (Get-Content $verOut -Raw).Trim() } else { "" }
Remove-Item -Force $verOut -ErrorAction SilentlyContinue
if ($vp.ExitCode -ne 0) { Fail "gyomu.exe -version が失敗しました（終了コード $($vp.ExitCode)）" }
if ($reported -notlike "*$fullVersion*") { Fail "gyomu.exe の版が合いません（$reported）" }

# ------------------------------------------------------------------ gyomu.exe の署名
# gyomu.exe は、インストーラに入れる前に署名する（入れてから署名すると、利用者の PC に入るものが未署名のままになる）。
# インストーラとアンインストーラは、Inno Setup が tools\sign-file.ps1 を呼んで署名し、その場で確かめる
if ($signing) {
  Step "gyomu.exe に署名して確かめます"
  $exe = Join-Path $dist "gyomu.exe"
  try { Invoke-CodeSign -File $exe -Config $signCfg } catch { Fail $_.Exception.Message }
  $r = Test-CodeSignature -File $exe -Config $signCfg
  if (-not $r.ok) { Fail "gyomu.exe の署名を確かめられません: $($r.problem)" }
  Write-Host "   状態 $($r.status)・拇印 $($r.thumbprint)・組織名 $($r.publisher)・タイムスタンプ $($r.timestamp)"
}

# ------------------------------------------------------------------ 中身の点検（圧縮する前の元のファイル）
Step "インストーラに入れるファイルを点検します（圧縮する前の元のファイル）"
$iss = Join-Path $root "installer\setup.iss"
# setup.iss の [Files] の Source を読む（{#ExeName} のほかの置き換えは使わない決まり）
$sources = New-Object System.Collections.Generic.List[object]
$section = ""
foreach ($line in (Get-Content $iss -Encoding UTF8)) {
  if ($line -match '^\s*\[(\w+)\]') { $section = $Matches[1]; continue }
  if ($section -ne "Files" -or $line -notmatch '^\s*Source:\s*"([^"]+)"') { continue }
  $src = $Matches[1].Replace("{#ExeName}", "gyomu.exe")
  if ($src -match '\{') { Fail "setup.iss の [Files] に、点検できない置き換えがあります: $src" }
  $sources.Add([pscustomobject]@{ Source = $src; Path = [System.IO.Path]::GetFullPath((Join-Path (Split-Path $iss) $src)); Optional = ($line -match 'skipifsourcedoesntexist') })
}
# インストーラに入れてよいファイル（利用者向けの説明・設定の例・ライセンスの全文）。ほかのものは入れない
$allowedNames = @("gyomu.exe", "README.txt", "config.example.yaml", "THIRD_PARTY_NOTICES.txt", "IPA_Font_License_Agreement_v1.0.txt", "LICENSE")
$secretPatterns = @('sk_live_', 'sk_test_', 'whsec_', 'AKIA[0-9A-Z]{16}', 'BEGIN (RSA |EC |OPENSSH |ENCRYPTED )?PRIVATE KEY', 'gyomu_session=', 'perm-users', 'sim-admin',
  'ANTHROPIC_API_KEY=', 'PAYMENT_SECRET_KEY=', 'GYOMU_TEST_SIGN_PFX_PASSWORD=', '127\.0\.0\.1:8780', 'localhost:8780')
# 利用者向けの文書に、開発の手順・試験用の接続先を入れない
$devPatterns = @('go run ', 'go build', 'npm run', 'npm install', 'GYOMU_TEST_', ':8780')
# 秘密の値そのもの（環境変数にあるもの）も探す（値は画面に出さない）
$secretValues = @(@($env:GYOMU_TEST_SIGN_PFX_PASSWORD) | Where-Object { $_ -and $_.Length -ge 12 })
$seen = @{}
foreach ($s in $sources) {
  $name = [System.IO.Path]::GetFileName($s.Path)
  if ($allowedNames -notcontains $name) { Fail "インストーラに、入れてよいファイルの一覧に無いもの（$($s.Source)）があります（tools\release.ps1 の一覧と setup.iss の [Files] を見直す）" }
  if (-not (Test-Path -LiteralPath $s.Path -PathType Leaf)) {
    if ($s.Optional) { continue }
    Fail "インストーラに入れるファイルがありません: $($s.Source)"
  }
  $seen[$name] = $true
  $bytes = [System.IO.File]::ReadAllBytes($s.Path)
  $text = [System.Text.Encoding]::GetEncoding(28591).GetString($bytes)
  foreach ($p in $secretPatterns) { if ($text -match $p) { Fail "$name に入れてはいけない文字列（$p）が見つかりました" } }
  foreach ($v in $secretValues) {
    if ([System.Text.Encoding]::UTF8.GetString($bytes).Contains($v)) { Fail "$name に、秘密の値（環境変数のパスワード）が入っています" }
  }
  if ($name -ne "gyomu.exe") {
    $u = [System.Text.Encoding]::UTF8.GetString($bytes)
    foreach ($p in $devPatterns) { if ($u.Contains($p)) { Fail "$name に、開発の手順・試験用の接続先（$p）が入っています（利用者向けの文書だけを入れる）" } }
  }
}
foreach ($must in @("gyomu.exe", "README.txt", "THIRD_PARTY_NOTICES.txt", "LICENSE")) { if (-not $seen[$must]) { Fail "インストーラに $must が入っていません" } }
Write-Host "   $($seen.Count) 個のファイルに、秘密・試験用・開発用の文字列は見つかりませんでした（$($secretPatterns.Count + $devPatterns.Count) 種類を確かめた）"

# ------------------------------------------------------------------ インストーラ
Step "インストーラを作ります"
$isccArgs = @("/Q", "/DProductName=$productName", "/DSetupName=$setupName", "/DInstallDirName=$installDir", "/DAppVersion=$Version", "/DPublisher=$publisherShown", "/DDataRootSuffix=$dataRootSuffix")
if ($signing) {
  # $q・$f は Inno Setup が置き換える（PowerShell に展開させないよう、単一引用符で組み立てる）。
  # 署名の設定は環境変数で渡す（パスワードを Inno Setup の引数・記録に出さない）
  Set-CodeSignEnv $signCfg
  $psExe = Join-Path $env:SystemRoot "System32\WindowsPowerShell\v1.0\powershell.exe"
  $signCmd = '$q' + $psExe + '$q -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $q' + (Join-Path $PSScriptRoot "sign-file.ps1") + '$q $f'
  $isccArgs += @("/Ssigntool=$signCmd", "/DSignToolName=signtool")
}
& $iscc @isccArgs $iss
$isccCode = $LASTEXITCODE
Clear-CodeSignEnv
if ($isccCode -ne 0) { Fail "インストーラを作れませんでした" }
$setupFile = Join-Path $dist "$setupName.exe"
if (-not (Test-Path $setupFile)) { Fail "インストーラが見つかりません: $setupFile" }

# ------------------------------------------------------------------ インストーラの署名の確かめ
$signed = "未署名（コード署名の証明書を使っていません。Windows の SmartScreen の確認画面が出ることがあります）"
if ($signing) {
  Step "インストーラの署名を確かめます"
  $r = Test-CodeSignature -File $setupFile -Config $signCfg
  if (-not $r.ok) { Fail "インストーラの署名を確かめられません: $($r.problem)" }
  Write-Host "   状態 $($r.status)・拇印 $($r.thumbprint)・組織名 $($r.publisher)・タイムスタンプ $($r.timestamp)"
  if ($signCfg.Mode -eq "pfx") {
    $signed = "試験の署名・配布禁止（試験の証明書 拇印 $expectThumb・信頼されていないルート・タイムスタンプ $TimestampUrl。gyomu.exe・インストーラ・アンインストーラ）"
  } else {
    $signed = "署名済み（gyomu.exe・インストーラ・アンインストーラ。証明書の拇印 $expectThumb・組織名 $expectPublisher・タイムスタンプ $TimestampUrl）"
  }
} else {
  $cautions.Add("コード署名をしていません。Windows の SmartScreen の確認画面が出ることがあります")
}

# ------------------------------------------------------------------ 記録
Step "記録を書きます"
$files = foreach ($name in @("$setupName.exe", "THIRD_PARTY_NOTICES.txt", "gyomu.exe")) {
  $item = Get-Item (Join-Path $dist $name)
  [pscustomobject]@{ name = $name; size = $item.Length; sha256 = (Get-FileHash $item.FullName -Algorithm SHA256).Hash.ToLower(); time = $item.LastWriteTime.ToString("yyyy-MM-dd HH:mm:ss zzz") }
}
$builtAt = (Get-Date).ToString("yyyy-MM-dd HH:mm:ss zzz")
$info = New-Object System.Text.StringBuilder
[void]$info.AppendLine("$productName 配布物の記録（無償のローカル版）")
[void]$info.AppendLine("")
[void]$info.AppendLine("作り方:           $modeLabel")
[void]$info.AppendLine("対応するコミット: $commit（ブランチ $branch）")
[void]$info.AppendLine("コミットの日時:   $commitDate")
[void]$info.AppendLine("コミットしていない変更: $(if ($dirty.Count -gt 0) { "あり（$($dirty.Count) 件。配布しない）" } else { 'なし' })")
[void]$info.AppendLine("版:               $fullVersion")
[void]$info.AppendLine("記録の作成:       $builtAt")
[void]$info.AppendLine("コード署名:       $signed")
[void]$info.AppendLine("")
[void]$info.AppendLine("ファイル（生成日時・大きさ・SHA-256）")
foreach ($f in $files) { [void]$info.AppendLine(("  {0,-28} {1}  {2,12} bytes  {3}" -f $f.name, $f.time, $f.size, $f.sha256)) }
[void]$info.AppendLine("")
[void]$info.AppendLine("・インストーラには gyomu.exe・利用者向けの README.txt・config.example.yaml・ライセンスの全文だけを入れる（installer\setup.iss の [Files]。一覧は tools\release.ps1 で照らす）")
[void]$info.AppendLine("・秘密情報・業務のデータベース・バックアップ・確認用のデータ・開発の手順は含まない（圧縮する前の元のファイルを点検済み）")
if ($cautions.Count -gt 0) {
  [void]$info.AppendLine("")
  [void]$info.AppendLine("注意:")
  foreach ($c in $cautions) { [void]$info.AppendLine("  - $c") }
}
if ($blockers.Count -gt 0) {
  [void]$info.AppendLine("")
  [void]$info.AppendLine("この配布物は公開しない（理由）:")
  foreach ($b in $blockers) { [void]$info.AppendLine("  - $b") }
}
[System.IO.File]::WriteAllText((Join-Path $dist "BUILD_INFO.txt"), $info.ToString(), $utf8)
[System.IO.File]::WriteAllText((Join-Path $dist "SHA256SUMS.txt"), (($files | ForEach-Object { "$($_.sha256)  $($_.name)" }) -join "`n") + "`n", $utf8)
[System.IO.File]::WriteAllText((Join-Path $dist ".version"), $fullVersion, $utf8)

Step "できました（$modeLabel）"
Get-Content (Join-Path $dist "BUILD_INFO.txt") -Encoding UTF8
if ($cautions.Count -gt 0) { Write-Host ""; Write-Host "注意が $($cautions.Count) 件あります（BUILD_INFO.txt）。" -ForegroundColor Yellow }
if ($blockers.Count -gt 0) { Write-Host ""; Write-Host "この配布物は公開しません（理由 $($blockers.Count) 件。BUILD_INFO.txt の最後）。" -ForegroundColor Yellow }
