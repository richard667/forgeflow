const STATUS_STYLES: Record<string, string> = {
  draft: 'bg-slate-100 text-slate-700 border-slate-200',
  active: 'bg-emerald-50 text-emerald-700 border-emerald-200',
  archived: 'bg-zinc-100 text-zinc-500 border-zinc-200',
  pending: 'bg-slate-100 text-slate-600 border-slate-200',
  running: 'bg-sky-50 text-sky-700 border-sky-200',
  waiting_approval: 'bg-amber-50 text-amber-800 border-amber-200',
  succeeded: 'bg-emerald-50 text-emerald-700 border-emerald-200',
  failed: 'bg-rose-50 text-rose-700 border-rose-200',
  skipped: 'bg-slate-100 text-slate-400 border-slate-200',
  cancelled: 'bg-orange-50 text-orange-700 border-orange-200',
}

const STATUS_LABELS: Record<string, string> = {
  draft: '草稿',
  active: '已发布',
  archived: '已归档',
  pending: '待执行',
  running: '运行中',
  waiting_approval: '待人工审批',
  succeeded: '已成功',
  failed: '已失败',
  skipped: '已跳过',
  cancelled: '已取消',
}

export function StatusBadge({ status }: { status: string }) {
  const cls = STATUS_STYLES[status] || 'bg-slate-100 text-slate-700 border-slate-200'
  const pulsing = status === 'running' || status === 'waiting_approval'
  return (
    <span className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium ${cls}`}>
      {pulsing && <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-current" />}
      {STATUS_LABELS[status] || status}
    </span>
  )
}

const DELIVERY_STYLES: Record<string, string> = {
  none: 'bg-slate-50 text-slate-500 border-slate-200',
  pending: 'bg-indigo-50 text-indigo-700 border-indigo-200',
  pushed: 'bg-sky-50 text-sky-700 border-sky-200',
  merged: 'bg-emerald-50 text-emerald-700 border-emerald-200',
  discarded: 'bg-zinc-100 text-zinc-500 border-zinc-200',
}

const DELIVERY_LABELS: Record<string, string> = {
  none: '无变更',
  pending: '待交付',
  pushed: '已 Push',
  merged: '已合并',
  discarded: '已清理',
}

export function DeliveryStatusBadge({ status }: { status?: string }) {
  if (!status) return null
  const cls = DELIVERY_STYLES[status] || 'bg-slate-50 text-slate-600 border-slate-200'
  return (
    <span className={`inline-flex items-center rounded-full border px-2 py-0.5 text-[11px] font-medium ${cls}`}>
      {DELIVERY_LABELS[status] || status}
    </span>
  )
}
