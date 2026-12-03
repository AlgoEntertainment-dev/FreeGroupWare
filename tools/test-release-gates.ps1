<#
.SYNOPSIS
  配布物の関所（tools\release.ps1）と、コード署名の確かめ（tools\codesign.ps1・tools\sign-file.ps1）の試験。

.DESCRIPTION
  1) 関所: 次のそれぞれで exit 1 になり、画面・実行ファイルを作り始める前に止まることを確かめる
     -Official なのに未署名・署名の引数の一部だけ（-Official でなくても）・-Official と -TestSignPfx の同時指定・
     -Official と -AllowDirty の同時指定・コミットしていない変更
  2) 署名の確かめ: 試験のたびに OpenSSL で作る試験の証明書（ファイルだけ。証明書ストアに入れない・どこにも信頼させない）で
     SignTool の /f で署名し、試験の作り方でだけ「信頼されていないルート」を受け付け、正式の作り方・別の署名者・別の組織名・
     署名のあとの書き換え・署名なし・タイムスタンプなしを受け付けないことを確かめる。Inno Setup から呼ぶ sign-file.ps1 も確かめる
  試験の鍵・パスワードは試験のたびに作り、終わったら消す。画面・記録に出さない。
  タイムスタンプ（RFC 3161）はネットワークを使う（-TimestampUrl。既定は DigiCert）。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File tools\test-release-gates.ps1
#>
param(
  [string]$SignToolPath = "C:\Program Files (x86)\Windows Kits\10\bin\10.0.19041.0\x64\signtool.exe",
  [string]$OpenSslPath = "C:\Program Files\Git\mingw64\bin\openssl.exe",
  [string]$TimestampUrl = "http://timestamp.digicert.com"
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = "Stop"
try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch { }
. (Join-Path $PSScriptRoot "codesign.ps1")
$root = Split-Path -Parent $PSScriptRoot
$psExe = Join-Path $env:SystemRoot "System32\WindowsPowerShell\v1.0\powershell.exe"
$failures = New-Object System.Collections.Generic.List[string]
$script:passed = 0
function Check([bool]$ok, [string]$name, [string]$detail = "") {
  if ($ok) { $script:passed++; Write-Host "  ok  $name" }
  else { $failures.Add($name); Write-Host "  NG  $name $detail" -ForegroundColor Red }
}
function Invoke-Quiet([string]$exe, [string[]]$arguments) {
  $prev = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try { $out = @(& $exe @arguments 2>&1 | ForEach-Object { [string]$_ }); $code = $LASTEXITCODE } finally { $ErrorActionPreference = $prev }
  return [pscustomobject]@{ Code = $code; Output = ($out -join "`n") }
}
# release.ps1 を別のプロセスで動かす（環境変数は、その間だけ入れる）
function Invoke-Release([string[]]$arguments, [hashtable]$envs = @{}) {
  $saved = @{}
  foreach ($k in $envs.Keys) { $saved[$k] = [Environment]::GetEnvironmentVariable($k); [Environment]::SetEnvironmentVariable($k, $envs[$k], "Process") }
  try { return Invoke-Quiet $psExe (@("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", (Join-Path $PSScriptRoot "release.ps1")) + $arguments) }
  finally { foreach ($k in $envs.Keys) { [Environment]::SetEnvironmentVariable($k, $saved[$k], "Process") } }
}
function New-Secret { $b = New-Object byte[] 24; (New-Object System.Security.Cryptography.RNGCryptoServiceProvider).GetBytes($b); return [Convert]::ToBase64String($b) }

# ------------------------------------------------------------------ 1) 関所
Write-Host "== 関所（作り始める前に止まる）" -ForegroundColor Cyan
$fakeThumb = "AB" * 20
$full = @("-SignToolPath", $SignToolPath, "-SignCertThumbprint", $fakeThumb, "-TimestampUrl", $TimestampUrl)
# コミットしていない変更を必ず作る（試験のあとで消す）
$dirtyFile = Join-Path $root "tools\.gate-test-dirty.tmp"
[System.IO.File]::WriteAllText($dirtyFile, "関所の試験（すぐ消す）")
try {
  $cases = @(
    @{ Name = "-Official なのに未署名"; Args = @("-Version", "0.2.0", "-Official"); Env = @{}; Want = "コード署名" },
    @{ Name = "-Official で署名の引数が一部だけ"; Args = @("-Version", "0.2.0", "-Official", "-SignToolPath", $SignToolPath); Env = @{}; Want = "揃いで" },
    @{ Name = "-Official でなくても署名の引数が一部だけなら止める"; Args = @("-Version", "0.2.0", "-SignToolPath", $SignToolPath, "-TimestampUrl", $TimestampUrl); Env = @{}; Want = "揃いで" },
    @{ Name = "-Official と -TestSignPfx の同時指定"; Args = @("-Version", "0.2.0", "-Official", "-TestSignPfx", "x.pfx", "-SignToolPath", $SignToolPath, "-TimestampUrl", $TimestampUrl); Env = @{}; Want = "同時に使えません" },
    @{ Name = "-Official と -AllowDirty の同時指定"; Args = @("-Version", "0.2.0", "-Official", "-AllowDirty") + $full; Env = @{}; Want = "同時に使えません" },
    @{ Name = "-Official でコミットしていない変更"; Args = @("-Version", "0.2.0", "-Official") + $full; Env = @{}; Want = "コミットしていない変更" },
    @{ Name = "-SignCertThumbprint と -TestSignPfx の同時指定"; Args = @("-Version", "0.2.0", "-AllowDirty", "-TestSignPfx", "x.pfx", "-SignCertThumbprint", $fakeThumb, "-SignToolPath", $SignToolPath, "-TimestampUrl", $TimestampUrl); Env = @{}; Want = "どちらか一方" },
    @{ Name = "削除した引数（-EntitlementKeys）は受け付けない"; Args = @("-Version", "0.2.0", "-AllowDirty", "-EntitlementKeys", "x"); Env = @{}; Want = "EntitlementKeys" }
  )
  foreach ($c in $cases) {
    $r = Invoke-Release $c.Args $c.Env
    $stoppedEarly = ($r.Output -notmatch "== 画面を作ります")
    Check (($r.Code -eq 1) -and ($r.Output -match [regex]::Escape($c.Want)) -and $stoppedEarly) $c.Name "（終了コード $($r.Code)）"
  }
} finally { Remove-Item -Force $dirtyFile -ErrorAction SilentlyContinue }

# ------------------------------------------------------------------ 2) 署名の確かめ
Write-Host "== 試験の証明書での署名と確かめ" -ForegroundColor Cyan
if (-not (Test-Path $SignToolPath) -or -not (Test-Path $OpenSslPath)) {
  Write-Host "  SignTool か OpenSSL が無いため、署名の試験を飛ばします" -ForegroundColor Yellow
} else {
  $work = Join-Path ([System.IO.Path]::GetTempPath()) ("gyomu-gate-test-" + [guid]::NewGuid().ToString("N"))
  New-Item -ItemType Directory $work | Out-Null
  $savedPw = $env:GYOMU_TEST_SIGN_PFX_PASSWORD
  try {
    $env:GYOMU_TEST_SIGN_PFX_PASSWORD = New-Secret
    function New-TestCert([string]$name, [string]$org) {
      $key = Join-Path $work "$name.key"; $crt = Join-Path $work "$name.crt"; $pfx = Join-Path $work "$name.pfx"
      $r = Invoke-Quiet $OpenSslPath @("req", "-x509", "-newkey", "rsa:2048", "-sha256", "-days", "1", "-nodes", "-keyout", $key, "-out", $crt,
        "-subj", "/CN=Gyomu Gate Test/O=$org", "-addext", "extendedKeyUsage=codeSigning", "-addext", "keyUsage=digitalSignature")
      if ($r.Code -ne 0) { throw "OpenSSL で試験の証明書を作れません" }
      # パスワードは環境変数で渡す（引数に書かない）
      $r = Invoke-Quiet $OpenSslPath @("pkcs12", "-export", "-out", $pfx, "-inkey", $key, "-in", $crt, "-passout", "env:GYOMU_TEST_SIGN_PFX_PASSWORD")
      if ($r.Code -ne 0) { throw "OpenSSL で PFX を作れません" }
      Remove-Item -Force $key
      $cert = Get-TestPfxCertificate $pfx
      return [pscustomobject]@{ Pfx = $pfx; Thumb = $cert.Thumbprint.ToUpperInvariant(); Org = (Get-SubjectOrganization $cert.Subject) }
    }
    $c1 = New-TestCert "one" "Gyomu Gate Test"
    $c2 = New-TestCert "two" "Gyomu Other Org"
    Check ($c1.Org -eq "Gyomu Gate Test" -and $c1.Thumb -ne $c2.Thumb) "試験の証明書を 2 つ作った（組織名を読める・拇印が違う）"
    Check ((Test-CodeSigningCertificate (Get-TestPfxCertificate $c1.Pfx)) -eq "") "試験の証明書は、期限内で、拡張キー使用法にコード署名がある"

    # 署名する対象（小さな実行ファイル）
    $target = Join-Path $work "target.exe"
    $go = @(@((Get-Command go.exe -ErrorAction SilentlyContinue | ForEach-Object Source)) + @("$env:LOCALAPPDATA\Programs\Go\bin\go.exe", "$env:ProgramFiles\Go\bin\go.exe") |
        Where-Object { $_ -and (Test-Path $_) }) | Select-Object -First 1
    if (-not $go) { throw "Go が見つかりません" }
    Push-Location (Join-Path $root "app")
    try { $r = Invoke-Quiet $go @("build", "-o", $target, "./cmd/notices") } finally { Pop-Location }
    if (-not (Test-Path $target)) { throw "署名する対象を作れません（go build）" }
    $copy = { param($name) $p = Join-Path $work $name; Copy-Item $target $p; return $p }

    $testCfg = New-CodeSignConfig -SignTool $SignToolPath -Mode pfx -Pfx $c1.Pfx -TimestampUrl $TimestampUrl -ExpectedThumbprint $c1.Thumb -ExpectedPublisher $c1.Org
    $signed = & $copy "signed.exe"
    Invoke-CodeSign -File $signed -Config $testCfg
    $r = Test-CodeSignature -File $signed -Config $testCfg
    Check ($r.ok -and $r.untrusted_root -and $r.status -eq "UnknownError" -and $r.timestamp) "試験の作り方: 試験の署名（信頼されていないルート・タイムスタンプあり）を受け付ける" $r.problem

    $officialCfg = New-CodeSignConfig -SignTool $SignToolPath -Mode store -Thumbprint $c1.Thumb -TimestampUrl $TimestampUrl -ExpectedThumbprint $c1.Thumb -ExpectedPublisher $c1.Org -Official
    $r = Test-CodeSignature -File $signed -Config $officialCfg
    Check (-not $r.ok -and $r.problem -match "Valid") "正式の作り方: 試験の証明書の署名（Valid でない）は受け付けない" $r.problem

    $wrongSigner = New-CodeSignConfig -SignTool $SignToolPath -Mode pfx -Pfx $c1.Pfx -TimestampUrl $TimestampUrl -ExpectedThumbprint $c2.Thumb -ExpectedPublisher $c1.Org
    $r = Test-CodeSignature -File $signed -Config $wrongSigner
    Check (-not $r.ok -and $r.problem -match "想定の署名者") "別の署名者（拇印が違う）は受け付けない" $r.problem

    $wrongOrg = New-CodeSignConfig -SignTool $SignToolPath -Mode pfx -Pfx $c1.Pfx -TimestampUrl $TimestampUrl -ExpectedThumbprint $c1.Thumb -ExpectedPublisher "別の会社"
    $r = Test-CodeSignature -File $signed -Config $wrongOrg
    Check (-not $r.ok -and $r.problem -match "組織名") "署名者の組織名が発行元と違えば受け付けない" $r.problem

    $unsigned = & $copy "unsigned.exe"
    $r = Test-CodeSignature -File $unsigned -Config $testCfg
    Check (-not $r.ok -and $r.problem -match "署名がありません") "署名なしは受け付けない" $r.problem

    $bytes = [System.IO.File]::ReadAllBytes($signed)
    $bytes[[int]($bytes.Length / 2)] = $bytes[[int]($bytes.Length / 2)] -bxor 0xFF
    $tampered = Join-Path $work "tampered.exe"
    [System.IO.File]::WriteAllBytes($tampered, $bytes)
    $r = Test-CodeSignature -File $tampered -Config $testCfg
    Check (-not $r.ok -and $r.status -eq "HashMismatch") "署名のあとの書き換えは受け付けない" "$($r.status) $($r.problem)"

    $noTs = & $copy "nots.exe"
    $s = Invoke-Quiet $SignToolPath @("sign", "/f", $c1.Pfx, "/p", $env:GYOMU_TEST_SIGN_PFX_PASSWORD, "/fd", "sha256", $noTs)
    $r = Test-CodeSignature -File $noTs -Config $testCfg
    Check (($s.Code -eq 0) -and -not $r.ok -and $r.problem -match "タイムスタンプ") "タイムスタンプの無い署名は受け付けない" $r.problem

    # Inno Setup から呼ぶ sign-file.ps1（設定は環境変数。パスワードは引数にも出力にも出さない）
    $viaInno = & $copy "via-inno.exe"
    Set-CodeSignEnv $testCfg
    try { $r = Invoke-Quiet $psExe @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", (Join-Path $PSScriptRoot "sign-file.ps1"), $viaInno) } finally { Clear-CodeSignEnv }
    Check (($r.Code -eq 0) -and ($r.Output -notmatch [regex]::Escape($env:GYOMU_TEST_SIGN_PFX_PASSWORD)) -and (Test-CodeSignature -File $viaInno -Config $testCfg).ok) "sign-file.ps1 で署名して確かめる（パスワードを出さない）"
    $viaInno2 = & $copy "via-inno2.exe"
    Set-CodeSignEnv $wrongSigner
    try { $r = Invoke-Quiet $psExe @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", (Join-Path $PSScriptRoot "sign-file.ps1"), $viaInno2) } finally { Clear-CodeSignEnv }
    Check ($r.Code -eq 1) "sign-file.ps1 は、想定と違う署名者なら 1 で終わる（インストーラを作らない）"

    Check ((Get-SubjectOrganization 'CN=a, O="Foo, Inc.", C=US') -eq "Foo, Inc." -and (Get-SubjectOrganization "CN=only") -eq "") "証明書の Subject から組織名を読む"
  } finally {
    $env:GYOMU_TEST_SIGN_PFX_PASSWORD = $savedPw
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
  }
}

Write-Host ""
if ($failures.Count -gt 0) {
  Write-Host "失敗 $($failures.Count) 件・成功 $($script:passed) 件" -ForegroundColor Red
  exit 1
}
Write-Host "すべて通りました（$($script:passed) 件）" -ForegroundColor Green
