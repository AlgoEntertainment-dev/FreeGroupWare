/** Vite が埋め込む値（お試し版の切り替えと、置き場所の基準）。 */
interface ImportMetaEnv {
  readonly VITE_DEMO?: string
  readonly BASE_URL: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}
