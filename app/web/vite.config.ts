import { existsSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { defineConfig } from 'vite'
import type { Plugin } from 'vite'
import react from '@vitejs/plugin-react'

// dist には .gitkeep だけを追跡している（app/web/embed.go 参照。Go は空のフォルダを埋め込めないため、
// フロントエンドを未ビルドでも go build が通るようにする印）。emptyOutDir がビルドのたびに dist を
// 空にしてこれを消してしまうので、ビルドのあとに作り直し、npm run build のあとも git status を汚さないようにする。
function keepDistGitkeep(): Plugin {
  return {
    name: 'keep-dist-gitkeep',
    apply: 'build',
    writeBundle(options) {
      const dir = options.dir ?? 'dist'
      const p = join(dir, '.gitkeep')
      if (!existsSync(p)) writeFileSync(p, '')
    },
  }
}

// 開発時は Vite の dev server（:5173）で画面を動かし、
// /api への要求だけを親機（:8765）へ転送する。
// 本番では tsc && vite build の成果物（dist）を Go の実行ファイルへ埋め込む。
export default defineConfig(({ mode }) => ({
  // お試し版（--mode demo）は、置き場所のフォルダを問わず開けるよう、資産を相対の場所で読む
  base: mode === 'demo' ? './' : '/',
  plugins: mode === 'demo' ? [react()] : [react(), keepDistGitkeep()],
  server: {
    port: 5173,
    // 開発中も社外へ露出させない
    host: '127.0.0.1',
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8765',
        changeOrigin: false,
      },
    },
  },
  build: {
    // お試し版は親機に埋め込む dist とは別のところへ出す
    outDir: mode === 'demo' ? 'dist-demo' : 'dist',
    emptyOutDir: true,
    // 出来上がりを 3 つに分ける（2026-09-27 の軽量化）。
    //
    // **遅延読み込みにはしない。**あとから読むと「この画面のヘルプ」のリンクが
    // 一拍おいて出ることになり、使い勝手が落ちる。分けるだけにして、
    // ブラウザには今までどおり最初にまとめて（並行して）取りに行かせる。
    //
    // 分ける利点は**別々に持ち回せること**。
    //   - vendor（React・ルーター・問い合わせの係）はほとんど変わらない
    //   - help（ヘルプの本文。466kB・gzip 113kB）は画面の直しでは変わらない
    //   - 業務の画面だけ直した版では、利用者は残りの 2 つを取り直さずに済む
    rollupOptions: {
      output: {
        manualChunks(id: string) {
          if (id.includes('/node_modules/')) return 'vendor'
          if (id.includes('/src/help/')) return 'help'
          return undefined
        },
      },
    },
    // 一覧や帳票の表示速度を重視するため、資産名にハッシュを付けて
    // 長期キャッシュできるようにする（サーバー側で immutable を返す）
    assetsDir: 'assets',
    sourcemap: false,
    chunkSizeWarningLimit: 900,
  },
}))
