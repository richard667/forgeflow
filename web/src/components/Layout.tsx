import { BookOpen, Bot, FolderGit2, GitBranch, History, KeyRound, LogOut, Server, Sparkles, User, Users, Workflow, X } from 'lucide-react'
import { useState } from 'react'
import { Link, NavLink, Outlet, useNavigate } from 'react-router-dom'
import { api, ApiError, clearAuth, getStoredUser, getStoredUsername } from '../api/client'

const BASE_NAV_ITEMS = [
  { to: '/projects', label: '项目仓库', icon: FolderGit2 },
  { to: '/workflows', label: '工作流编排', icon: Workflow },
  { to: '/workers', label: '节点管理', icon: Server },
  { to: '/skills', label: 'Skill 管理', icon: BookOpen },
  { to: '/agents', label: 'Agent 管理', icon: Bot },
  { to: '/assistants', label: 'AI 小助手', icon: Sparkles },
  { to: '/runs', label: '运行历史', icon: History },
]

export function Layout() {
  const navigate = useNavigate()
  const storedUser = getStoredUser()
  const username = getStoredUsername() || 'admin'
  const isAdmin = storedUser?.role === 'admin'

  const [pwOpen, setPwOpen] = useState(false)
  const [oldPw, setOldPw] = useState('')
  const [newPw, setNewPw] = useState('')
  const [pwSaving, setPwSaving] = useState(false)
  const [pwErr, setPwErr] = useState('')
  const [pwOk, setPwOk] = useState('')

  const navItems = isAdmin
    ? [...BASE_NAV_ITEMS, { to: '/users', label: '团队成员', icon: Users }]
    : BASE_NAV_ITEMS

  const handleLogout = () => {
    clearAuth()
    navigate('/login', { replace: true })
  }

  const handleChangePassword = async () => {
    if (!oldPw || !newPw) {
      setPwErr('请填写原密码与新密码（8-72 字节）')
      return
    }
    setPwSaving(true)
    setPwErr('')
    setPwOk('')
    try {
      await api.changePassword(oldPw, newPw)
      setOldPw('')
      setNewPw('')
      setPwOk('密码已修改，其他终端旧令牌已失效')
      setTimeout(() => {
        setPwOpen(false)
        setPwOk('')
      }, 900)
    } catch (err) {
      setPwErr(err instanceof ApiError ? err.message : '修改密码失败')
    } finally {
      setPwSaving(false)
    }
  }

  return (
    <div className="flex h-screen flex-col bg-slate-50">
      <header className="flex h-14 shrink-0 items-center justify-between gap-3 border-b border-slate-200 bg-white px-4 shadow-2xs">
        <div className="flex min-w-0 items-center gap-3">
          <Link to="/workflows" className="flex shrink-0 items-center gap-2 text-slate-900">
            <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-indigo-600 text-white">
              <GitBranch className="h-4 w-4" />
            </div>
            <span className="text-base font-bold tracking-tight">forgeflow</span>
          </Link>

          <nav className="flex min-w-0 items-center gap-0.5 overflow-x-auto">
            {navItems.map(({ to, label, icon: Icon }) => (
              <NavLink
                key={to}
                to={to}
                className={({ isActive }) =>
                  `inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-2 py-1.5 text-[13px] font-medium transition ${
                    isActive ? 'bg-indigo-50 text-indigo-700' : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900'
                  }`
                }
              >
                <Icon className="h-3.5 w-3.5 shrink-0" />
                {label}
              </NavLink>
            ))}
          </nav>
        </div>

        <div className="flex shrink-0 items-center gap-2">
          <button
            type="button"
            onClick={() => {
              setPwErr('')
              setPwOk('')
              setPwOpen(true)
            }}
            title="修改本人密码"
            className="inline-flex items-center gap-1.5 whitespace-nowrap rounded-full bg-slate-100 px-3 py-1 text-xs font-medium text-slate-700 hover:bg-slate-200"
          >
            <User className="h-3.5 w-3.5 text-slate-500" />
            {username}
            {storedUser?.role && (
              <span className="rounded bg-white/80 px-1.5 py-0.2 text-[10px] font-semibold uppercase text-indigo-700">
                {storedUser.role}
              </span>
            )}
          </button>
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

      {pwOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/40 p-4">
          <div className="w-full max-w-sm rounded-2xl bg-white p-6 shadow-xl">
            <div className="flex items-center justify-between">
              <h2 className="flex items-center gap-1.5 text-base font-bold text-slate-900">
                <KeyRound className="h-4 w-4 text-indigo-600" />
                修改密码
              </h2>
              <button type="button" onClick={() => setPwOpen(false)} className="text-slate-400 hover:text-slate-600">
                <X className="h-5 w-5" />
              </button>
            </div>
            {pwErr && (
              <div role="alert" className="mt-3 rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700">
                {pwErr}
              </div>
            )}
            {pwOk && (
              <div className="mt-3 rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs text-emerald-700">
                {pwOk}
              </div>
            )}
            <div className="mt-4 space-y-3">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">原密码 *</label>
                <input
                  type="password"
                  value={oldPw}
                  onChange={(e) => setOldPw(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600">新密码 *（8-72 字节）</label>
                <input
                  type="password"
                  value={newPw}
                  onChange={(e) => setNewPw(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 px-3 py-2 text-sm focus:border-indigo-500 focus:outline-none"
                />
              </div>
            </div>
            <div className="mt-5 flex justify-end gap-2">
              <button
                type="button"
                onClick={() => setPwOpen(false)}
                className="rounded-lg border border-slate-200 px-4 py-2 text-sm text-slate-600 hover:bg-slate-50"
              >
                取消
              </button>
              <button
                type="button"
                disabled={pwSaving}
                onClick={() => void handleChangePassword()}
                className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
              >
                {pwSaving ? '提交中...' : '确认修改'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
