import { useEffect, useState, type ReactNode } from 'react'
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom'
import { api, clearAuth, getToken } from './api/client'
import { Layout } from './components/Layout'
import { AgentListPage } from './pages/AgentListPage'
import { AssistantPage } from './pages/AssistantPage'
import { LoginPage } from './pages/LoginPage'
import { ProjectsPage } from './pages/ProjectsPage'
import { RunDetailPage } from './pages/RunDetailPage'
import { RunHistoryPage } from './pages/RunHistoryPage'
import { SkillListPage } from './pages/SkillListPage'
import { UsersPage } from './pages/UsersPage'
import { WorkerListPage } from './pages/WorkerListPage'
import { WorkflowEditorPage } from './pages/WorkflowEditorPage'
import { WorkflowListPage } from './pages/WorkflowListPage'

function RequireAuth({ children }: { children: ReactNode }) {
  const [checking, setChecking] = useState(true)
  const [authed, setAuthed] = useState(false)

  useEffect(() => {
    const token = getToken()
    if (!token) {
      setAuthed(false)
      setChecking(false)
      return
    }
    api
      .me()
      .then(() => setAuthed(true))
      .catch(() => {
        clearAuth()
        setAuthed(false)
      })
      .finally(() => setChecking(false))
  }, [])

  if (checking) {
    return <div className="flex h-screen items-center justify-center text-sm text-slate-500">正在校验登录状态...</div>
  }
  if (!authed) {
    return <Navigate to="/login" replace />
  }
  return <>{children}</>
}

export function App() {
  return (
    <BrowserRouter>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route
          path="/"
          element={
            <RequireAuth>
              <Layout />
            </RequireAuth>
          }
        >
          <Route index element={<Navigate to="/workflows" replace />} />
          <Route path="projects" element={<ProjectsPage />} />
          <Route path="workflows" element={<WorkflowListPage />} />
          <Route path="workflows/:id" element={<WorkflowEditorPage />} />
          <Route path="workers" element={<WorkerListPage />} />
          <Route path="skills" element={<SkillListPage />} />
          <Route path="agents" element={<AgentListPage />} />
          <Route path="assistants" element={<AssistantPage />} />
          <Route path="runs" element={<RunHistoryPage />} />
          <Route path="runs/:id" element={<RunDetailPage />} />
          <Route path="users" element={<UsersPage />} />
        </Route>
        <Route path="*" element={<Navigate to="/workflows" replace />} />
      </Routes>
    </BrowserRouter>
  )
}
