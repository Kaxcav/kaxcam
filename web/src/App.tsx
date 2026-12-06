import { lazy, Suspense } from 'react'

const CamPage = lazy(() => import('@/cam/CamPage'))
const Dashboard = lazy(() => import('@/dashboard/Dashboard'))

/** `/cam` ou `/r/<room>/cam` é a página do celular; qualquer outro caminho abre o painel. */
function isCamPath(pathname: string): boolean {
  return /^\/(?:r\/[0-9a-f]{24}\/)?cam\/?$/.test(pathname)
}

export default function App() {
  const Page = isCamPath(window.location.pathname) ? CamPage : Dashboard
  return (
    <Suspense fallback={null}>
      <Page />
    </Suspense>
  )
}
