#!/usr/bin/env bash
# 開発用の環境設定（Git Bash / WSL）
#
# 使い方:  source ./tools/env.sh
#
# 現在のシェルにだけ Go へのパスを追加します。システム設定は変更しません。

GO_BIN="/c/Users/$USER/AppData/Local/Programs/Go/bin"
[ -d "$GO_BIN" ] || GO_BIN="$LOCALAPPDATA/Programs/Go/bin"

if [ -x "$GO_BIN/go.exe" ] || [ -x "$GO_BIN/go" ]; then
  case ":$PATH:" in
    *":$GO_BIN:"*) ;;
    *) export PATH="$GO_BIN:$PATH" ;;
  esac
else
  echo "警告: Go が $GO_BIN に見つかりません。https://go.dev/dl/ を参照してください。" >&2
fi

# CGO なしで単一実行ファイルを作るexport CGO_ENABLED=0

# 開発時のデータ保存先（業務データを本番の場所と混ぜない）
: "${GYOMU_DATA_DIR:=$LOCALAPPDATA/GyomuDev}"
export GYOMU_DATA_DIR

echo "開発環境を設定しました。"
command -v go   >/dev/null && echo "  go          : $(go version)"   || echo "  go          : 見つかりません"
command -v node >/dev/null && echo "  node        : $(node --version)" || echo "  node        : 見つかりません"
echo "  CGO_ENABLED : $CGO_ENABLED"
echo "  データ保存先: $GYOMU_DATA_DIR"
