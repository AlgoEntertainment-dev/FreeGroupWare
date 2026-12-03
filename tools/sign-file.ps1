<#
.SYNOPSIS
  1 つのファイルに署名して、確かめる（Inno Setup の SignTool から、インストーラとアンインストーラのために呼ばれる）。

.DESCRIPTION
  署名の設定は、tools\release.ps1 が環境変数（GYOMU_SIGN_*）で渡す。パスワードは元の環境変数
  （GYOMU_TEST_SIGN_PFX_PASSWORD）のままで、引数には書かない（Inno Setup の画面・記録に出さないため）。
  署名できない・確かめられないときは 1 で終わる（Inno Setup はインストーラを作らない）。
#>
param([Parameter(Mandatory = $true, Position = 0)][string]$File)

Set-StrictMode -Version 2.0
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "codesign.ps1")

try {
  $cfg = Get-CodeSignConfigFromEnv
  Invoke-CodeSign -File $File -Config $cfg
  $r = Test-CodeSignature -File $File -Config $cfg
  if (-not $r.ok) { throw $r.problem }
  Write-Host "署名して確かめました: $([System.IO.Path]::GetFileName($File))（拇印 $($r.thumbprint)）"
  exit 0
} catch {
  Write-Host "署名できませんでした: $(Hide-Secret ([string]$_))"
  exit 1
}
