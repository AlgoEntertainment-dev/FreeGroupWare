/**
 * 端末の見分け（画面の出し分けだけに使う）。
 *
 * 指で操作する端末（スマートフォン・タブレット）には、ファイルを選ぶ口のほかに
 * 「カメラで撮る」を出す。パソコンでは、押しても写真を選ぶ画面が開くだけで分かりにくいため出さない。
 */
import { useEffect, useState } from 'react'

/** 指で操作する端末か（カメラの口を出すかの判断に使う）。 */
export function useTouchDevice(): boolean {
  const [touch, setTouch] = useState(() => matchCoarse())
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(pointer: coarse)')
    const onChange = () => setTouch(mq.matches)
    onChange()
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return touch
}

function matchCoarse(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(pointer: coarse)').matches
}
