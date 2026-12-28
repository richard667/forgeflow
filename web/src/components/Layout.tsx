import { BookOpen, Bot, GitBranch, History, LogOut, Server, Sparkles, User, Workflow } from 'lucide-react'
import { Link, NavLink, Outlet, useNavigate } from 'react-router-dom'
import { clearAuth, getStoredUsername } from '../api/client'

const NAV_ITEMS = [
  { to: '/workflows', label: '工作流编排', icon: Workflow },
  { to: '/workers', label: '节点管理', icon: Server },
  { to: '/skills', label: 'Skill 管理', icon: BookOpen },
  { to: '/agents', label: 'Agent 管理', icon: Bot },
  { to: '/assistants', label: 'AI 小助手', icon: Sparkles },
  { to: '/runs', label: '运行历史', icon: History },
]

export function Layout() {
  const navigate = useNavigate()
  const username = getStoredUsername() || 'admin'

  const handleLogout = () => {
    clearAuth()
    navigate('/login', { replace: true })
  }

  return (
    <div className="flex h-screen flex-col bg-slate-50">
      <header className="flex h-14 shrink-0 items-center justify-between gap-4 border-b border-slate-200 bg-white px-5 shadow-2xs">
        <div className="flex min-w-0 items-center gap-4">
          <Link to="/workflows" className="flex shrink-0 items-center gap-2 text-slate-900">
            <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-indigo-600 text-white">
              <GitBranch className="h-4 w-4" />
            </div>
            <span className="text-base font-bold tracking-tight">forgeflow</span>
          </Link>

          <nav className="flex min-w-0 items-center gap-1 overflow-x-auto">
            {NAV_ITEMS.map(({ to, label, icon: Icon }) => (
              <NavLink
                key={to}
                to={to}
                className={({ isActive }) =>
                  `inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-lg px-2.5 py-1.5 text-sm font-medium transition ${
                    isActive ? 'bg-indigo-50 text-indigo-700' : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900'
                  }`
                }
              >
                <Icon className="h-4 w-4 shrink-0" />
                {label}
              </NavLink>
            ))}
          </nav>
        </div>

        <div className="flex shrink-0 items-center gap-2.5">
          <div className="inline-flex items-center gap-1.5 whitespace-nowrap rounded-full bg-slate-100 px-3 py-1 text-xs font-medium text-slate-700">
            <User className="h-3.5 w-3.5 text-slate-500" />
            {username}
          </div>
          <button
            type="button"
            onClick={handleLogout}
            className="inline-flex items-center gap-1 whitespace-nowrap rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-600 hover:bg-slate-100 hover:text-slate-900"
          >
            <LogOut className="h-3.5 w-3.5" />
            退出
          </button>
        </div>
      </header>

      <main className="min-h-0 flex-1 overflow-auto">
        <Outlet />
      </main>
    </div>
  )
}
