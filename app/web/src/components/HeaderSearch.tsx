/**
 * 画面の上の「全データから検索」の欄。
 *
 * - 探す言葉は URL に載せない。検索の画面へは router の state で渡す（アドレス・閲覧の履歴・親機のアクセスの記録に残さない）
 * - 入力の候補（ブラウザの入力の履歴）は出さない。渡したあとは欄を空にする
 */
import { useState } from 'react'
import { useNavigate } from 'react-router-dom'

export function HeaderSearch() {
  const navigate = useNavigate()
  const [q, setQ] = useState('')
  return (
    <form
      className="appbar-search"
      role="search"
      autoComplete="off"
      onSubmit={(e) => {
        e.preventDefault()
        navigate('/search', { state: { q: q.trim(), at: Date.now() } })
        setQ('')
      }}
    >
      <input
        type="text"
        value={q}
        onChange={(e) => setQ(e.target.value)}
        aria-label="全データから検索"
        placeholder="全データから検索"
        autoComplete="off"
        autoCorrect="off"
        spellCheck={false}
        maxLength={200}
      />
      <button type="submit" className="btn btn-sm">検索</button>
    </form>
  )
}
