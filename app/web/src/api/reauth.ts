/**
 * 再認証（パスワードをもう一度入れて、本人であることを確かめる）。
 * 完全削除・会社のデータの全消去の直前に使う。確かめると、そのログインだけ 5 分のあいだ続けて操作できる。
 * パスワードは送るだけで、画面の状態・記録に残さない。
 */
import { ApiError, api } from './client'

export interface ReauthStatus {
  fresh: boolean
  fresh_until?: string
  window_seconds: number
}

export const reauthApi = {
  status: () => api.get<ReauthStatus>('/api/auth/reauth'),
  confirm: (password: string) => api.post<ReauthStatus & { ok: boolean }>('/api/auth/reauth', { password }),
}

/** 直前の再認証が要ると断られたか（403 reauth_required）。 */
export function isReauthRequired(err: unknown): boolean {
  return err instanceof ApiError && err.status === 403 && err.code === 'reauth_required'
}
