import { Navigate, Route, Routes } from 'react-router-dom'
import { Layout } from './components/Layout'
import { RequireAuth } from './components/RequireAuth'
import { useAuth } from './context/AuthContext'
import { TicketsPage } from './pages/TicketsPage'
import { WorkbenchPage } from './pages/WorkbenchPage'

function AppRoutes() {
  const { userId } = useAuth()
  // Remount the route tree whenever the authenticated identity changes (including
  // disconnect) so no component-local tickets, jobs, reports or polling survive.
  return (
    <Routes key={userId === null ? 'disconnected' : `user-${userId}`}>
      <Route element={<Layout />}>
        <Route path="/" element={<Navigate to="/tickets" replace />} />
        <Route
          path="/tickets"
          element={
            <RequireAuth>
              <TicketsPage />
            </RequireAuth>
          }
        />
        <Route
          path="/tickets/:ticketId/jobs/:jobId"
          element={
            <RequireAuth>
              <WorkbenchPage />
            </RequireAuth>
          }
        />
        <Route path="*" element={<Navigate to="/tickets" replace />} />
      </Route>
    </Routes>
  )
}

export default function App() {
  return <AppRoutes />
}
