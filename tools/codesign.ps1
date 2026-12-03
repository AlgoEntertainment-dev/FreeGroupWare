# コード署名（Authenticode）の共通の処理（tools/release.ps1 と tools/sign-file.ps1 が読み込む）。
#
#  - 署名は SignTool の sign /fd sha256 /tr <RFC 3161 のタイムスタンプの URL> /td sha256 で行う
#  - 正式の証明書: 証明書ストアにある証明書（ハードウェアの鍵を含む）を拇印（/sha1）で選ぶ。秘密鍵をファイルにしない
#  - 試験の証明書: PFX のファイル（/f）と、パスワード（環境変数 GYOMU_TEST_SIGN_PFX_PASSWORD）。配布しない
#    （試験の証明書は、どこにも「信頼済み」として入れない。証明書ストアも変えない）
#  - 署名のあとに Get-AuthenticodeSignature で確かめる: 署名者の拇印・組織名（O=）・タイムスタンプ・状態。
#    正式は「Valid」と signtool verify /pa /tw。試験は「信頼されていないルート」（UnknownError）まで受け付ける
#  - パスワード・秘密鍵を、画面・ログ・ファイルに出さない

Set-StrictMode -Version 2.0

$script:TestPfxPasswordEnv = "GYOMU_TEST_SIGN_PFX_PASSWORD"

# Get-SubjectOrganization は、証明書の Subject（例 "CN=…, O=株式会社…, C=JP"）から組織名（O=）を取り出す。無ければ空。
function Get-SubjectOrganization([string]$Subject) {
  $m = [regex]::Match([string]$Subject, '(?:^|,\s*)O=(?:"((?:[^"]|"")*)"|([^,]*))')
  if (-not $m.Success) { return "" }
  if ($m.Groups[1].Success) { return $m.Groups[1].Value.Replace('""', '"').Trim() }
  return $m.Groups[2].Value.Trim()
}

# Test-CodeSigningCertificate は、署名に使える証明書か（期限内・拡張キー使用法に codeSigning）を確かめ、問題を返す（無ければ空）。
function Test-CodeSigningCertificate($Cert) {
  if ($null -eq $Cert) { return "証明書が見つかりません" }
  $now = Get-Date
  if ($Cert.NotAfter -lt $now -or $Cert.NotBefore -gt $now) {
    return "証明書の有効期間の外です（$($Cert.NotBefore.ToString('yyyy-MM-dd'))〜$($Cert.NotAfter.ToString('yyyy-MM-dd'))）"
  }
  $eku = @($Cert.Extensions | Where-Object { $_ -is [System.Security.Cryptography.X509Certificates.X509EnhancedKeyUsageExtension] })
  if ($eku.Count -eq 0 -or -not @($eku[0].EnhancedKeyUsages | Where-Object { $_.Value -eq "1.3.6.1.5.5.7.3.3" })) {
    return "証明書の拡張キー使用法に「コード署名」（1.3.6.1.5.5.7.3.3）がありません"
  }
  return ""
}

# Get-TestPfxCertificate は、試験の PFX から証明書（秘密鍵を持つもの）を読む。証明書ストアには入れず、秘密鍵もこの PC に残さない。
function Get-TestPfxCertificate([string]$Path) {
  $pw = [Environment]::GetEnvironmentVariable($script:TestPfxPasswordEnv)
  if ($null -eq $pw) { throw "環境変数 $($script:TestPfxPasswordEnv) に、試験の証明書（PFX）のパスワードを入れてください" }
  # EphemeralKeySet（32）: 秘密鍵をこの PC の鍵の置き場に書かずに、メモリの中だけで読む
  $flags = [System.Security.Cryptography.X509Certificates.X509KeyStorageFlags]32
  $col = New-Object System.Security.Cryptography.X509Certificates.X509Certificate2Collection
  try { $col.Import($Path, $pw, $flags) } catch { throw "試験の証明書（PFX）を読めません（ファイルかパスワードを確かめてください）: $Path" }
  $leaf = @($col | Where-Object { $_.HasPrivateKey })
  if ($leaf.Count -ne 1) { throw "試験の証明書（PFX）には、秘密鍵のある証明書を 1 つだけ入れてください: $Path" }
  return $leaf[0]
}

# Get-StoreCertificate は、証明書ストア（現在の利用者・この PC の「個人」）から、拇印で証明書を読む（読むだけ。ストアは変えない）。
function Get-StoreCertificate([string]$Thumbprint) {
  foreach ($loc in @("Cert:\CurrentUser\My", "Cert:\LocalMachine\My")) {
    $p = Join-Path $loc $Thumbprint
    if (Test-Path $p) { return Get-Item $p }
  }
  return $null
}

# ConvertTo-Thumbprint は、拇印を大文字の 16 進の 40 文字にそろえる（空白・区切りを除く）。形が違えば空。
function ConvertTo-Thumbprint([string]$Value) {
  $t = ([string]$Value -replace '[\s:\u200e]', '').ToUpperInvariant()
  if ($t -match '^[0-9A-F]{40}$') { return $t }
  return ""
}

# New-CodeSignConfig は、署名の設定を作る（Mode は store か pfx）。ExpectedThumbprint・ExpectedPublisher は、確かめるときの想定の署名者。
function New-CodeSignConfig {
  param(
    [Parameter(Mandatory = $true)][string]$SignTool,
    [Parameter(Mandatory = $true)][ValidateSet("store", "pfx")][string]$Mode,
    [string]$Thumbprint = "",
    [string]$Pfx = "",
    [Parameter(Mandatory = $true)][string]$TimestampUrl,
    [Parameter(Mandatory = $true)][string]$ExpectedThumbprint,
    [string]$ExpectedPublisher = "",
    [switch]$Official
  )
  return @{
    SignTool = $SignTool; Mode = $Mode; Thumbprint = $Thumbprint; Pfx = $Pfx; TimestampUrl = $TimestampUrl
    ExpectedThumbprint = $ExpectedThumbprint; ExpectedPublisher = $ExpectedPublisher; Official = [bool]$Official
  }
}

# 署名の設定を、子のプロセス（Inno Setup から呼ぶ tools\sign-file.ps1）へ環境変数で渡す（秘密は入れない。パスワードは元の環境変数のまま）。
$script:SignEnvNames = @{
  SignTool = "GYOMU_SIGN_TOOL"; Mode = "GYOMU_SIGN_MODE"; Thumbprint = "GYOMU_SIGN_THUMBPRINT"; Pfx = "GYOMU_SIGN_PFX"
  TimestampUrl = "GYOMU_SIGN_TIMESTAMP_URL"; ExpectedThumbprint = "GYOMU_SIGN_EXPECT_THUMBPRINT"
  ExpectedPublisher = "GYOMU_SIGN_EXPECT_PUBLISHER"; Official = "GYOMU_SIGN_OFFICIAL"
}

function Set-CodeSignEnv([hashtable]$Config) {
  foreach ($k in $script:SignEnvNames.Keys) {
    $v = [string]$Config[$k]
    if ($k -eq "Official") { $v = if ($Config.Official) { "1" } else { "" } }
    [Environment]::SetEnvironmentVariable($script:SignEnvNames[$k], $v, "Process")
  }
}

function Clear-CodeSignEnv {
  foreach ($n in $script:SignEnvNames.Values) { [Environment]::SetEnvironmentVariable($n, $null, "Process") }
}

function Get-CodeSignConfigFromEnv {
  $c = @{}
  foreach ($k in $script:SignEnvNames.Keys) { $c[$k] = [string][Environment]::GetEnvironmentVariable($script:SignEnvNames[$k]) }
  if (-not $c.SignTool -or -not $c.Mode -or -not $c.TimestampUrl -or -not $c.ExpectedThumbprint) {
    throw "署名の設定（GYOMU_SIGN_*）がありません。tools\release.ps1 から呼んでください"
  }
  $c.Official = ($c.Official -eq "1")
  return $c
}

# Hide-Secret は、文字列の中のパスワードの値を伏せる（signtool の出力をそのまま画面に出さないため）。
function Hide-Secret([string]$Text) {
  $pw = [Environment]::GetEnvironmentVariable($script:TestPfxPasswordEnv)
  if ($pw) { return $Text.Replace($pw, "********") }
  return $Text
}

# Invoke-CodeSign は、ファイルに署名する（失敗したら例外）。
function Invoke-CodeSign {
  param([Parameter(Mandatory = $true)][string]$File, [Parameter(Mandatory = $true)][hashtable]$Config)
  $a = @("sign", "/fd", "sha256", "/tr", $Config.TimestampUrl, "/td", "sha256")
  if ($Config.Mode -eq "store") {
    $a += @("/sha1", $Config.Thumbprint)
  } else {
    $pw = [Environment]::GetEnvironmentVariable($script:TestPfxPasswordEnv)
    if ($null -eq $pw) { throw "環境変数 $($script:TestPfxPasswordEnv) に、試験の証明書（PFX）のパスワードを入れてください" }
    $a += @("/f", $Config.Pfx, "/p", $pw)
  }
  $a += @($File)
  $prev = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try { $out = @(& $Config.SignTool @a 2>&1 | ForEach-Object { [string]$_ }); $code = $LASTEXITCODE } finally { $ErrorActionPreference = $prev }
  # 終了コード 2（警告。タイムスタンプが取れなかったときなど）も失敗にする
  if ($code -ne 0) {
    Write-Host (Hide-Secret ($out -join "`n"))
    throw "署名できませんでした（signtool の終了コード $code）: $File"
  }
}

# Test-CodeSignature は、署名を確かめて結果を返す（ok・status・thumbprint・publisher・timestamp・untrusted_root・problem）。
# 署名者の拇印と組織名が想定と一致し、タイムスタンプがあり、正式は Valid と signtool verify /pa /tw が通ること。
# 試験（Official でない）は、信頼されていないルート（UnknownError）まで受け付ける。
function Test-CodeSignature {
  param([Parameter(Mandatory = $true)][string]$File, [Parameter(Mandatory = $true)][hashtable]$Config)
  $r = [ordered]@{ ok = $false; file = $File; status = ""; thumbprint = ""; publisher = ""; timestamp = ""; untrusted_root = $false; problem = "" }
  $sig = Get-AuthenticodeSignature -LiteralPath $File
  $r.status = [string]$sig.Status
  if ($null -eq $sig.SignerCertificate) { $r.problem = "署名がありません（状態 $($r.status)）"; return [pscustomobject]$r }
  $r.thumbprint = ([string]$sig.SignerCertificate.Thumbprint).ToUpperInvariant()
  $r.publisher = Get-SubjectOrganization $sig.SignerCertificate.Subject
  if ($sig.TimeStamperCertificate) { $r.timestamp = [string]$sig.TimeStamperCertificate.Subject }
  if ($r.thumbprint -ne $Config.ExpectedThumbprint) {
    $r.problem = "署名者（拇印 $($r.thumbprint)）が、想定の署名者（拇印 $($Config.ExpectedThumbprint)）と違います"
  } elseif ($Config.ExpectedPublisher -and $r.publisher -ne $Config.ExpectedPublisher) {
    $r.problem = "署名者の組織名（$($r.publisher)）が、発行元（$($Config.ExpectedPublisher)）と違います"
  } elseif (-not $sig.TimeStamperCertificate) {
    $r.problem = "タイムスタンプがありません（証明書の期限が切れると、署名が無効になります）"
  } elseif ($Config.Official) {
    if ($sig.Status -ne "Valid") {
      $r.problem = "署名の状態が Valid ではありません（$($r.status)・$($sig.StatusMessage)）"
    } else {
      $prev = $ErrorActionPreference
      $ErrorActionPreference = "Continue"
      try { $null = & $Config.SignTool verify /pa /tw $File 2>&1; $code = $LASTEXITCODE } finally { $ErrorActionPreference = $prev }
      if ($code -ne 0) { $r.problem = "signtool verify /pa /tw で確かめられません（終了コード $code）" } else { $r.ok = $true }
    }
  } elseif ($sig.Status -eq "Valid") {
    $r.ok = $true
  } elseif ($sig.Status -eq "UnknownError") {
    # 試験の証明書は、信頼されたルートにつながらない（どこにも信頼させないため）。署名そのもの（ハッシュ）は壊れていない
    $r.untrusted_root = $true
    $r.ok = $true
  } else {
    $r.problem = "署名の状態が $($r.status) です（$($sig.StatusMessage)）"
  }
  return [pscustomobject]$r
}
