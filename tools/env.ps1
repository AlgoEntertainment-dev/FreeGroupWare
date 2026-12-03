# 開発用の環境設定（PowerShell）
#
# 使い方:  . .\tools\env.ps1        ← 先頭のドットとスペースが必要です
#
# このスクリプトは Go へのパスを「現在のセッションだけ」に追加します。
# システムの環境変数は変更しません。

$ErrorActionPreference = 'Stop'

$goRoot = Join-Path $env:LOCALAPPDATA 'Programs\Go'
$goBin  = Join-Path $goRoot 'bin'

if (-not (Test-Path (Join-Path $goBin 'go.exe'))) {
    Write-Warning "Go が $goBin に見つかりません。"
    Write-Host   "  インストール方法:"
    Write-Host   "    winget install GoLang.Go"
    Write-Host   "  または https://go.dev/dl/ から go1.27.1.windows-amd64.zip を取得し、"
    Write-Host   "  $env:LOCALAPPDATA\Programs\ に展開してください（Go\bin\go.exe になるように）。"
} elseif ($env:PATH -notlike "*$goBin*") {
    $env:PATH = "$goBin;$env:PATH"
}

# ビルド設定: CGO なしで単一実行ファイルを作る$env:CGO_ENABLED = '0'

# 開発時のデータ保存先。業務データを本番の場所と混ぜないため、リポジトリ外の作業領域を使う。
if (-not $env:GYOMU_DATA_DIR) {
    $env:GYOMU_DATA_DIR = Join-Path $env:LOCALAPPDATA 'GyomuDev'
}

Write-Host "開発環境を設定しました。" -ForegroundColor Green
try   { Write-Host ("  go           : " + (& go version)) }
catch { Write-Host "  go           : 見つかりません" -ForegroundColor Yellow }
try   { Write-Host ("  node         : " + (& node --version)) }
catch { Write-Host "  node         : 見つかりません" -ForegroundColor Yellow }
Write-Host   "  CGO_ENABLED  : $env:CGO_ENABLED"
Write-Host   "  データ保存先 : $env:GYOMU_DATA_DIR"
