import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { RouterProvider, createBrowserRouter, createHashRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from './App'
import { SessionProvider } from './app/SessionContext'
import { registerServiceWorker } from './app/pwa'
import { ApiError } from './api/client'
import { ConfirmPopupProvider } from './components/ConfirmPopup'
import { DEMO_MODE, demoNotAvailable } from './demo/demoMode'
import { installDemoFetch, installDemoLinkGuard } from './demo/demoFetch'
import { DemoBanner } from './demo/DemoBanner'
import './styles.css'

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      // 一覧の表示速度を優先し、短時間の再取得を抑える
      staleTime: 10_000,
      refetchOnWindowFocus: false,
      retry: (failureCount, error) => {
        // 権限や入力の誤りは何度試しても直らないため、再試行しない
        if (error instanceof ApiError && error.status >= 400 && error.status < 500) {
          return false
        }
        return failureCount < 2
      },
    },
    mutations: {
      retry: false,
    },
  },
})

const container = document.getElementById('root')
if (!container) {
  throw new Error('#root が見つかりません')
}

function render(root: HTMLElement) {
  // 「入力途中で画面を離れるときの確認」（useBlocker）にはデータルーターが必要。
  // 画面の振り分け自体は App の中の <Routes> で行う。
  // お試し版は、置き場所（GitHub Pages の下のフォルダ）を問わず開けるよう、画面の場所を # のあとに持つ
  const routes = [{ path: '*', element: <App /> }]
  const router = DEMO_MODE ? createHashRouter(routes) : createBrowserRouter(routes)
  createRoot(root).render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        {DEMO_MODE && <DemoBanner />}
        <SessionProvider>
          <ConfirmPopupProvider>
            <RouterProvider router={router} />
          </ConfirmPopupProvider>
        </SessionProvider>
      </QueryClientProvider>
    </StrictMode>,
  )
}

if (DEMO_MODE) {
  // お試し版: 親機の代わりに、記録した見本の返事で答える（ログインなし・保存なし）。画面の入れ物は控えない
  installDemoLinkGuard(demoNotAvailable)
  installDemoFetch(`${import.meta.env.BASE_URL}demo-data.json`).then(
    () => render(container),
    (e: unknown) => { container.textContent = e instanceof Error ? e.message : 'お試し版を開けませんでした。' },
  )
} else {
  // スマートフォンの「ホーム画面に追加」で使う、画面の入れ物だけを控える仕掛け
  registerServiceWorker()
  render(container)
}
