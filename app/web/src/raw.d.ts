/** ソースをそのまま文字として読む（試験で、画面の行き先の一覧を確かめるのに使う。Vite・Vitest の ?raw）。 */
declare module '*?raw' {
  const content: string
  export default content
}

/**
 * フォルダの中のソースをまとめて文字として読む（Vite・Vitest の import.meta.glob）。
 * 試験で、画面のソース全体に決めごと（ブラウザの永続の置き場を使わない等）が守られているかを確かめるのに使う。
 */
interface ImportMeta {
  glob(
    pattern: string,
    options: { query: '?raw'; eager: true; import: 'default' },
  ): Record<string, string>
}

/**
 * 試験だけで使う node の口（styles.css は ?raw で読めないため、ファイルとして読む）。
 * この画面のもとには @types/node を入れていない（ブラウザで動く画面に node の型は要らない）ので、
 * 使う分だけをここに書く。画面のコードからは使わない。
 */
declare module 'node:fs' {
  export function readFileSync(path: string, encoding: 'utf8'): string
}
declare module 'node:url' {
  export function fileURLToPath(url: string | URL): string
}
