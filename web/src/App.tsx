import { lazy, Suspense } from 'react'

const CamPage = lazy(() => import('@/cam/CamPage'))
const Dashboard = lazy(() => import('@/dashboard/Dashboard'))

/** `/cam` é a página do celular; qualquer outro caminho abre o painel. Os dois são o mesmo index.html. */
function isCamPath(pathname: string): boolean {
  return /^\/cam\/?$/.test(pathname)
}

export default function App() {
  const Page = isCamPath(window.location.pathname) ? CamPage : Dashboard
  return (
    <Suspense fallback={null}>
      <Page />
    </Suspense>
  )
}
