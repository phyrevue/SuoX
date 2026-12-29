import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  ChevronDown,
  ChevronUp,
  Download,
  Eraser,
  Gauge,
  ListChecks,
  Pause,
  Play,
  Square,
  Trash2,
} from 'lucide-react';
import { ISSUE_STATES, TERMINAL_STATES } from '../constants/states';
import { useTransferSpeeds, useTransferTasks } from '../state/transferStore';
import type { TransferItem, TransferTask } from '../types/models';
import { formatBytes, formatSpeed, routeBadge, stateBadge } from '../utils/format';
import { isTaskRunning, sumActiveTransferSpeed } from '../utils/transferStats';
import { api } from '../api/bridge';
import { getStoredPref, setStoredPref } from '../utils/storage';
import { MOTION_BASE_MS, usePresenceState } from '../utils/motion';
import { useI18n, type I18nKey } from '../i18n';

type DrawerTab = 'all' | 'active' | 'done' | 'failed';

function verifyMeta(mode: string): { label: I18nKey; tip: I18nKey } | null {
  switch (mode) {
    case 'full_sha256':
      return { label: 'verifyFull', tip: 'verifyFullTip' };
    case 'remote_sha256':
      return { label: 'verifyRemote', tip: 'verifyRemoteTip' };
    case 'sample_sha256':
      return { label: 'verifySample', tip: 'verifySampleTip' };
    case 'rsync_checksum':
      return { label: 'verifyRsync', tip: 'verifyRsyncTip' };
    case 'server_copy':
      return { label: 'verifyServerCopy', tip: 'verifyServerCopyTip' };
    default:
      return null;
  }
}

export interface TaskActions {
  onPause: (taskId: string) => void;
  onResume: (taskId: string) => void;
  onDownloadSnapshot: (task: TransferTask) => void;
  onCancel: (taskId: string) => void;
  onDelete: (taskId: string) => void;
  onClearFinished: () => void;
}

interface TransferDrawerProps {
  actions: TaskActions;
  preferSnapshotDownload: boolean;
}

const TaskRow: React.FC<{
  task: TransferTask;
  bps: number;
  expanded: boolean;
  items?: TransferItem[];
  actions: TaskActions;
  preferSnapshotDownload: boolean;
  onToggleExpand: (taskId: string) => void;
}> = React.memo(({ task, bps, expanded, items, actions, preferSnapshotDownload, onToggleExpand }) => {
  const { t } = useI18n();
  const pct =
    task.totalBytes > 0
      ? Math.min(100, Math.round((task.transferredBytes / task.totalBytes) * 100))
      : task.state === 'done'
        ? 100
        : 0;
  const rb = routeBadge(task.kind === 'copy' && task.routeMode === 'same_host' ? 'sftp' : task.routeMode);
  const sb = stateBadge(task.state);
  const isTerminal = TERMINAL_STATES.has(task.state);
  const isRunning = isTaskRunning(task);
  const canResume = !isTerminal && !isRunning;
  const canDownloadSnapshot = task.state === 'failed' && !isRunning && !task.snapshotDownload && !task.isDir &&
    task.srcEndpoint.startsWith('sftp:') && task.dstEndpoint === 'local' &&
    (task.errorMsg.startsWith('transfer: source file changed') ||
      task.errorMsg.startsWith('transfer: integrity checksum mismatch before commit'));
  const resumeAsSnapshot = preferSnapshotDownload && canDownloadSnapshot && task.kind === 'copy';

  return (
    <div className="px-3 py-1.5 text-xs">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0 cursor-pointer" onClick={() => onToggleExpand(task.id)}>
          <span className={`px-1.5 py-0.5 text-[10px] rounded border shrink-0 inline-flex items-center gap-1.5 ${rb.className}`}>
            {rb.dotColor && (
              <span className="w-1.5 h-1.5 rounded-full shrink-0" style={{ backgroundColor: rb.dotColor }} />
            )}
            {t(rb.key)}
          </span>
          <span className="px-1.5 py-0.5 text-[10px] rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] shrink-0">
            {t(task.snapshotDownload ? 'kindSnapshot' : task.kind === 'move' ? 'kindMove' : 'kindCopy')}
          </span>
          <span
            className="font-mono truncate text-[var(--text-primary)]"
            title={`${task.srcPath} → ${task.dstPath}`}
          >
            {task.srcPath} → {task.dstPath}
          </span>
        </div>

        <div className="flex items-center gap-2 shrink-0">
          <span className={`font-medium ${sb.className}`}>{t(sb.key)}</span>
          <span className="font-mono tabular-nums text-[var(--text-muted)] text-[11px]">
            {formatBytes(task.transferredBytes)} / {formatBytes(task.totalBytes)}
            {bps > 0 && isRunning ? ` · ${formatSpeed(bps)}` : ''}
          </span>

          {isRunning && (
            <button
              onClick={() => actions.onPause(task.id)}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              title={t('pauseTip')}
            >
              <Pause className="w-3.5 h-3.5" />
            </button>
          )}
          {canResume && (
            <button
              onClick={() => resumeAsSnapshot ? actions.onDownloadSnapshot(task) : actions.onResume(task.id)}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--status-ok)]"
              title={t(resumeAsSnapshot ? 'resumeAsSnapshotTip' : 'resumeTip')}
            >
              <Play className="w-3.5 h-3.5" />
            </button>
          )}
          {!isTerminal && (
            <button
              onClick={() => actions.onCancel(task.id)}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--status-danger)]"
              title={t('cancelTip')}
            >
              <Square className="w-3 h-3" />
            </button>
          )}
          {isTerminal && (
            <button
              onClick={() => actions.onDelete(task.id)}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--status-danger)]"
              title={t('deleteRecordTip')}
            >
              <Trash2 className="w-3.5 h-3.5" />
            </button>
          )}
        </div>
      </div>

      {/* Progress bar */}
      <div className="mt-1 h-[3px] w-full bg-[var(--bg-elevated)] rounded-full overflow-hidden">
        <div
          className="h-full w-full progress-fill rounded-full"
          style={{
            transform: `scaleX(${pct / 100})`,
            backgroundColor:
              task.state === 'failed'
                ? 'var(--status-danger)'
                : task.state === 'done'
                  ? 'var(--status-ok)'
                  : task.state === 'paused'
                    ? 'var(--status-warn)'
                    : 'var(--accent)',
          }}
        />
      </div>

      {task.errorMsg && (
        <div className="mt-1 flex items-center gap-1 text-[11px] text-[var(--status-warn)]">
          <AlertTriangle className="w-3 h-3 shrink-0" />
          <span className="min-w-0 truncate">{task.errorMsg}</span>
          {canDownloadSnapshot && (
            <button
              type="button"
              onClick={() => actions.onDownloadSnapshot(task)}
              className="ml-1 flex shrink-0 items-center gap-1 rounded px-1 py-0.5 text-[var(--accent-text)] hover:bg-[var(--bg-hover)]"
            >
              <Download className="h-3 w-3" />
              {t('ctxDownloadSnapshot')}
            </button>
          )}
        </div>
      )}

      {/* Expanded per-item audit info */}
      {expanded && items && (
        <div className="mt-1.5 pl-2 border-l-2 border-[var(--border-strong)] space-y-1 text-[11px] text-[var(--text-muted)]">
          {items.map((it) => {
            const vm = verifyMeta(it.verifyMode);
            const route = routeBadge(task.kind === 'copy' && it.routeMode === 'same_host' ? 'sftp' : it.routeMode);
            return (
              <div key={it.id} className="flex items-center justify-between gap-2 font-mono">
                <span className="truncate">{it.isDir ? `${it.relPath}/` : it.relPath}</span>
                <span className="shrink-0">
                  {!it.isDir && <span>{t(route.key)} · </span>}
                  [{it.state}] {t('watermarkLabel')} {formatBytes(it.committedOffset)}/{formatBytes(it.sourceSize)}
                  {it.skipped && <span> · {t('skippedLabel')}</span>}
                  {it.verifyMode && (
                    <span title={vm ? t(vm.tip) : undefined}>
                      {' '}· {t('verifyLabel')}:{vm ? t(vm.label) : it.verifyMode}
                    </span>
                  )}
                </span>
              </div>
            );
          })}
          {(task.srcEndpoint.startsWith('sftp:') || task.dstEndpoint.startsWith('sftp:')) && (
            <div className="text-[10px] opacity-80">{t('sftpDurabilityNote')}</div>
          )}
        </div>
      )}
    </div>
  );
});
TaskRow.displayName = 'TaskRow';

const DEFAULT_DRAWER_HEIGHT = 148;
const MIN_DRAWER_HEIGHT = 68;
const COLLAPSE_THRESHOLD = 42;
const DRAWER_HEIGHT_SUFFIX = 'drawer-height';
const DRAWER_OPEN_SUFFIX = 'drawer-open';

function maxDrawerHeight(): number {
  return Math.max(220, Math.floor(window.innerHeight * 0.65));
}

function clampDrawerHeight(h: number): number {
  return Math.round(Math.max(MIN_DRAWER_HEIGHT, Math.min(maxDrawerHeight(), h)));
}

export const TransferDrawer: React.FC<TransferDrawerProps> = React.memo(({ actions, preferSnapshotDownload }) => {
  const { t } = useI18n();
  const tasks = useTransferTasks();
  const speeds = useTransferSpeeds();
  const [open, setOpen] = useState(() => getStoredPref(DRAWER_OPEN_SUFFIX) !== '0');
  const [height, setHeight] = useState(() => {
    const raw = Number(getStoredPref(DRAWER_HEIGHT_SUFFIX));
    if (Number.isFinite(raw) && raw >= MIN_DRAWER_HEIGHT) return clampDrawerHeight(raw);
    return DEFAULT_DRAWER_HEIGHT;
  });
  const [resizing, setResizing] = useState(false);
  const [activeTab, setActiveTab] = useState<DrawerTab>('all');
  const [expandedTaskId, setExpandedTaskId] = useState<string | null>(null);
  const expandedRef = useRef<string | null>(null);
  const [taskItems, setTaskItems] = useState<Record<string, TransferItem[]>>({});

  // Expand/collapse animation: the body stays mounted while it collapses, and
  // opens from a committed 0 px height so the change to `height` transitions.
  const body = usePresenceState(open, MOTION_BASE_MS);
  const bodyRef = useRef<HTMLDivElement>(null);
  const [expanded, setExpanded] = useState(open);
  useLayoutEffect(() => {
    if (!open) {
      setExpanded(false);
      return;
    }
    void bodyRef.current?.offsetHeight;
    setExpanded(true);
  }, [open]);

  useEffect(() => {
    setStoredPref(DRAWER_OPEN_SUFFIX, open ? '1' : '0');
  }, [open]);

  useEffect(() => {
    setStoredPref(DRAWER_HEIGHT_SUFFIX, String(height));
  }, [height]);

  useEffect(() => {
    const onWindowResize = () => setHeight((cur) => clampDrawerHeight(cur));
    window.addEventListener('resize', onWindowResize);
    return () => window.removeEventListener('resize', onWindowResize);
  }, []);

  const handleResizeStart = useCallback(
    (e: React.MouseEvent) => {
      e.preventDefault();
      const startY = e.clientY;
      const startOpen = open;
      const startHeight = open ? height : 0;
      setResizing(true);
      document.body.style.cursor = 'row-resize';

      const onMove = (ev: MouseEvent) => {
        const deltaUp = startY - ev.clientY;
        const proposed = startHeight + deltaUp;
        if (proposed < COLLAPSE_THRESHOLD) {
          setOpen(false);
          return;
        }
        if (!startOpen && deltaUp < 16) return;
        setOpen(true);
        setHeight(clampDrawerHeight(proposed));
      };
      const onUp = () => {
        setResizing(false);
        document.body.style.cursor = '';
        window.removeEventListener('mousemove', onMove);
        window.removeEventListener('mouseup', onUp);
      };
      window.addEventListener('mousemove', onMove);
      window.addEventListener('mouseup', onUp);
    },
    [open, height],
  );

  const handleResetHeight = useCallback(() => {
    setOpen(true);
    setHeight(clampDrawerHeight(DEFAULT_DRAWER_HEIGHT));
  }, []);

  const counts = useMemo(() => {
    let active = 0;
    let done = 0;
    let issue = 0;
    let finished = 0;
    for (const x of tasks) {
      if (!TERMINAL_STATES.has(x.state)) active++;
      if (x.state === 'done') done++;
      if (ISSUE_STATES.has(x.state)) issue++;
      if (TERMINAL_STATES.has(x.state)) finished++;
    }
    return { active, done, issue, finished };
  }, [tasks]);

  const totalSpeed = useMemo(() => sumActiveTransferSpeed(tasks, speeds), [tasks, speeds]);

  const filteredTasks = useMemo(() => {
    switch (activeTab) {
      case 'active':
        return tasks.filter((x) => !TERMINAL_STATES.has(x.state));
      case 'done':
        return tasks.filter((x) => x.state === 'done' || x.state === 'canceled');
      case 'failed':
        return tasks.filter((x) => ISSUE_STATES.has(x.state));
      default:
        return tasks;
    }
  }, [tasks, activeTab]);

  const toggleExpand = useCallback((taskId: string) => {
    const next = expandedRef.current === taskId ? null : taskId;
    expandedRef.current = next;
    setExpandedTaskId(next);
    if (next === null) return;
    void api
      .listTaskItems(taskId)
      .then((items) => setTaskItems((prev) => ({ ...prev, [taskId]: items })))
      .catch(() => {
        // Ignore item fetch error if task was cleared.
      });
  }, []);

  return (
    <div className="relative bg-[var(--bg-surface)] border-t border-[var(--border-subtle)] shrink-0 select-none">
      {/* Hairline Vertical Resize Hit-Strip */}
      <div
        onMouseDown={handleResizeStart}
        onDoubleClick={handleResetHeight}
        title={t('drawerResizeTip')}
        className={`absolute -top-[2px] left-0 right-0 h-[5px] cursor-row-resize z-10 transition-colors ${
          resizing ? 'bg-[var(--accent)]/60' : 'hover:bg-[var(--accent)]/40'
        }`}
      />

      <div className="h-7 flex items-center justify-between gap-2 px-3 text-xs text-[var(--text-secondary)]">
        <div className="flex items-center gap-3 min-w-0">
          <button onClick={() => setOpen((v) => !v)} className="flex items-center gap-2 hover:text-[var(--text-primary)]">
            <ListChecks className="w-3.5 h-3.5 text-[var(--text-muted)]" />
            <span className="font-medium">{t('queueTitle')}</span>
            <span className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] font-mono tabular-nums text-[10px] text-[var(--text-muted)]">
              {t('queueSummary', { active: counts.active, total: tasks.length })}
            </span>
          </button>

          {/* Queue filter tabs */}
          {open && (
            <div className="flex items-center gap-1 text-[11px]">
              {(
                [
                  ['all', t('tabAll'), tasks.length],
                  ['active', t('tabActive'), counts.active],
                  ['done', t('tabDone'), counts.done],
                  ['failed', t('tabFailed'), counts.issue],
                ] as const
              ).map(([key, label, count]) => (
                <button
                  key={key}
                  onClick={() => setActiveTab(key)}
                  className={`px-2 py-0.5 rounded-md transition-colors ${
                    activeTab === key
                      ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                      : 'text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  {label} ({count})
                </button>
              ))}
            </div>
          )}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {totalSpeed > 0 && (
            <span
              className="px-2 py-0.5 rounded-md bg-[var(--bg-elevated)] text-[var(--text-secondary)] text-[11px] font-mono tabular-nums flex items-center gap-1 shrink-0"
              title={t('queueTotalSpeedTip')}
            >
              <Gauge className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
              <span>{t('queueTotalSpeed', { speed: formatSpeed(totalSpeed) })}</span>
            </span>
          )}
          {open && counts.finished > 0 && (
            <button
              onClick={actions.onClearFinished}
              className="px-2 py-0.5 rounded-md text-[11px] bg-[var(--bg-elevated)] hover:opacity-90 text-[var(--text-muted)] hover:text-[var(--text-primary)] flex items-center gap-1"
            >
              <Eraser className="w-3 h-3" />
              {t('clearFinished')}
            </button>
          )}
          <button onClick={() => setOpen((v) => !v)} className="p-0.5 text-[var(--text-muted)] hover:text-[var(--text-primary)]">
            {open ? <ChevronDown className="w-4 h-4" /> : <ChevronUp className="w-4 h-4" />}
          </button>
        </div>
      </div>

      {body.mounted && (
        <div
          ref={bodyRef}
          inert={!open}
          data-resizing={resizing}
          style={{ height: `${expanded ? height : 0}px` }}
          className="drawer-body overflow-auto divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)] bg-[var(--bg-canvas)] select-text"
        >
          {filteredTasks.length === 0 ? (
            <div className="h-full flex items-center justify-center px-4 text-center text-xs text-[var(--text-muted)]">
              {t('queueEmpty')}
            </div>
          ) : (
            filteredTasks.map((task) => (
              <TaskRow
                key={task.id}
                task={task}
                bps={speeds[task.id] ?? 0}
                expanded={expandedTaskId === task.id}
                items={taskItems[task.id]}
                actions={actions}
                preferSnapshotDownload={preferSnapshotDownload}
                onToggleExpand={toggleExpand}
              />
            ))
          )}
        </div>
      )}
    </div>
  );
});
TransferDrawer.displayName = 'TransferDrawer';
