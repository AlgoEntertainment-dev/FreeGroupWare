#!/usr/bin/env bash
# 横断検索の性能の測り方（R-30）
#
# 同じ PC・同じ設定・同じデータで、前（例: 93327a9 の作業ツリー）と後の作業ツリーの性能を測り、比べる。
#
# 使い方（このリポジトリの一番上で。Git Bash・Linux・macOS）:
#   tools/search-bench.sh run <作業ツリー> <出力の置き場> [回数（既定 3）]
#   tools/search-bench.sh summarize <出力の置き場>
#   tools/search-bench.sh compare <前の出力の置き場> <後の出力の置き場>
#
# 例:
#   git worktree add ../search-before 93327a9
#   tools/search-bench.sh run ../search-before bench/before 3
#   tools/search-bench.sh run .                bench/after  3
#   tools/search-bench.sh compare bench/before bench/after
#
# run は、作業ツリーの app で、次の性能の試験（GYOMU_PERF=1 のときだけ動く）を「回数」だけ動かし、
# <出力の置き場>/run<N>/ に結果の JSON と記録を書き、まとめ（<出力の置き場>/summary.json）を作る。
#   - TestSearchPerformance     … ひとりで探す（3 文字以上・2 文字。中央値・95%）・10 人と 50 人の同時（95%・毎秒の件数・失敗の数）・
#                                 作り直しのあいだの検索（95%）・1000 件をまとめて直した直後の次の検索・多くの記録に当たる語・索引の大きさ
#   - TestSearchMailPerformance … 社内メール 10 万通の会社の、1 ページ目・ページ送り・絞り込み・20 人の同時・作り直し
# どちらの試験も、決まった乱数の種で同じデータ（業務の記録 10.4 万件と社内メール 10 万通）を作る（前後で同じ）。
# まとめは、回数ぶんの中央値。目標（ひとり 95% 500ms・10 人同時 95% 1 秒・50 人同時 95% 2 秒・作り直しのあいだ 95% 1 秒・失敗 0）に届いたかも書く。
#
# 注意
#   - ほかの重い処理を止めた静かな PC で動かす（1 回 約 6〜10 分。回数 3 で 30 分ほど）。前と後は同じ PC・同じ電源の設定で続けて動かす
#   - GOMAXPROCS・GOGC などの設定は、前後で同じにする（指定しなければ Go の既定）
#   - Go は PATH の go を使う（無ければ Windows の既定の場所）。GO=... で指定もできる
#   - 前の作業ツリーの試験は、前のコードの測り方で測る（どちらの試験も、同じ名前・同じ JSON の形。後で足した値は、後だけにある）
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

GO="${GO:-}"
if [ -z "$GO" ]; then
  if command -v go >/dev/null 2>&1; then
    GO=go
  elif [ -x "/c/Users/${USER:-${USERNAME:-}}/AppData/Local/Programs/Go/bin/go.exe" ]; then
    GO="/c/Users/${USER:-${USERNAME:-}}/AppData/Local/Programs/Go/bin/go.exe"
  else
    echo "Go が見つかりません（GO=... で go の場所を指定してください）" >&2
    exit 1
  fi
fi

# native は、Go（Windows の exe）に渡すパスを、Windows の形にする（Git Bash のとき）。
native() {
  if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s' "$1"; fi
}

usage() {
  sed -n '2,32p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

summarize() {
  "$GO" run "$(native "$here/searchbench/main.go")" summarize "$(native "$1")"
}

cmd="${1:-}"
case "$cmd" in
run)
  tree="${2:?作業ツリーを指定してください}"
  out="${3:?出力の置き場を指定してください}"
  runs="${4:-3}"
  if [ ! -d "$tree/app/internal/search" ]; then
    echo "$tree/app/internal/search がありません（作業ツリーの一番上を指定してください）" >&2
    exit 1
  fi
  tree="$(cd "$tree" && pwd)"
  mkdir -p "$out"
  out="$(cd "$out" && pwd)"
  commit="$(git -C "$tree" rev-parse HEAD 2>/dev/null || echo unknown)"
  cpus="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo "${NUMBER_OF_PROCESSORS:-unknown}")"
  cat > "$out/env.json" <<EOF
{
  "tree": "$(native "$tree")",
  "commit": "$commit",
  "go": "$("$GO" version)",
  "cpus": "$cpus",
  "gomaxprocs": "${GOMAXPROCS:-}",
  "gogc": "${GOGC:-}",
  "runs": $runs,
  "started_at": "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
}
EOF
  echo "作業ツリー: $tree（$commit）→ $out"
  for i in $(seq 1 "$runs"); do
    d="$out/run$i"
    mkdir -p "$d"
    echo "[$i/$runs] TestSearchPerformance（$(date +%H:%M:%S)）"
    if ! (cd "$tree/app" && GYOMU_PERF=1 GYOMU_PERF_OUT="$(native "$d/perf.json")" \
      "$GO" test ./internal/search/ -run 'TestSearchPerformance$' -count=1 -timeout 90m -v >"$d/perf.log" 2>&1); then
      echo "失敗しました（$d/perf.log を見てください）" >&2
      exit 1
    fi
    echo "[$i/$runs] TestSearchMailPerformance（$(date +%H:%M:%S)）"
    if ! (cd "$tree/app" && GYOMU_PERF=1 GYOMU_PERF_MAIL_SEARCH_OUT="$(native "$d/perf-mail.json")" \
      "$GO" test ./internal/search/ -run 'TestSearchMailPerformance$' -count=1 -timeout 90m -v >"$d/perf-mail.log" 2>&1); then
      echo "失敗しました（$d/perf-mail.log を見てください）" >&2
      exit 1
    fi
  done
  summarize "$out"
  ;;
summarize)
  summarize "${2:?出力の置き場を指定してください}"
  ;;
compare)
  "$GO" run "$(native "$here/searchbench/main.go")" compare "$(native "${2:?前の出力の置き場を指定してください}")" \
    "$(native "${3:?後の出力の置き場を指定してください}")"
  ;;
*)
  usage
  exit 2
  ;;
esac
