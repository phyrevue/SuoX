import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ArrowLeft, ArrowLeftRight, ArrowRight, GitCompare, Play, RefreshCw, X } from 'lucide-react';
import { api } from '../api/bridge';
import { DIFF_ROW_HEIGHT, DIFF_ROW_OVERSCAN } from '../constants/ui';
import type { CompareSummary, DiffStatus, PaneTab, ServerToServerPolicy, SyncDirection } from '../types/models';
import { formatBytes, formatTime } from '../utils/format';
import { createLatestRequests } from '../utils/latestRequest';
import { selectableSyncEntries, selectedSyncEntries } from '../utils/syncSelection';
import { useModalA11y } from '../utils/useModalA11y';
import { useVirtualScroll } from '../utils/useVirtualScroll';
import { useI18n, type I18nKey } from '../i18n';

interface SyncDiffModalProps {
  leftTab: PaneTab;
  rightTab: PaneTab;
  preferSnapshotDownload: boolean;
  serverToServer: ServerToServerPolicy;
  onClose: () => void;
  onSyncStarted: (count: number) => void;
}

function statusMeta(st: DiffStatus): { key: I18nKey; dot?: string } {
  switch (st) {
    case 'left_only':
      return { key: 'diffLeftOnly', dot: 'var(--accent)' };
    case 'right_only':
      return { key: 'diffRightOnly', dot: 'var(--status-info)' };
    case 'left_newer':
      return { key: 'diffLeftNewer', dot: 'var(--status-ok)' };
    case 'right_newer':
      return { key: 'diffRightNewer', dot: 'var(--status-warn)' };
    case 'different':
      return { key: 'diffDifferent', dot: 'var(--status-danger)' };
    default:
      return { key: 'diffSame' };
  }
}

export const SyncDiffModal: React.FC<SyncDiffModalProps> = ({
  leftTab,
  rightTab,
  preferSnapshotDownload,
  serverToServer,
  onClose,
  onSyncStarted,
}) => {
  const { t } = useI18n();
  const [requests] = useState(createLatestRequests);
  const [recursive, setRecursive] = useState(true);
  const [compareHash, setCompareHash] = useState(false);
  const [showSame, setShowSame] = useState(false);
  const [direction, setDirection] = useState<SyncDirection>('left_to_right');
  const [loading, setLoading] = useState(false);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState('');
  const [selection, setSelection] = useState<Set<string>>(() => new Set());
  const [report, setReport] = useState<{ key: string; summary: CompareSummary } | null>(null);
  const { endpointId: leftEndpoint, path: leftDir } = leftTab;
  const { endpointId: rightEndpoint, path: rightDir } = rightTab;
  const includeHidden = leftTab.showHidden || rightTab.showHidden;
  const requestKey = JSON.stringify([leftEndpoint, leftDir, rightEndpoint, rightDir, recursive, includeHidden, compareHash]);
  const summary = report?.key === requestKey ? report.summary : null;

  const runCompare = useCallback(async () => {
    const isLatest = requests.start('scan');
    setLoading(true);
    setReport(null);
    setSelection(new Set());
    setError('');
    try {
      const result = await api.compareDirectories({
        leftEndpoint, leftDir, rightEndpoint, rightDir, recursive, includeHidden, compareHash,
      });
      if (isLatest()) setReport({ key: requestKey, summary: result });
    } catch (err) {
      if (isLatest()) setError(String(err));
    } finally {
      if (isLatest()) setLoading(false);
    }
  }, [requests, requestKey, leftEndpoint, leftDir, rightEndpoint, rightDir, recursive, includeHidden, compareHash]);

  useEffect(() => {
    void runCompare();
    return () => requests.invalidate('scan');
  }, [requests, runCompare]);

  const visibleEntries = useMemo(() => {
    if (!summary) return [];
    return summary.entries.filter((e) => showSame || e.status !== 'same');
  }, [summary, showSame]);

  // Large directory comparisons can hold tens of thousands of rows; render only
  // the visible window so the modal stays responsive.
  const scrollRef = useRef<HTMLDivElement>(null);
  const containerRef = useRef<HTMLDivElement>(null);
  useModalA11y(containerRef, onClose);
  const { scrollTop, viewportHeight, onScroll, resetScroll } = useVirtualScroll(scrollRef, 480);
  useEffect(() => {
    resetScroll();
  }, [requestKey, showSame, resetScroll]);

  const total = visibleEntries.length;
  const startIdx = Math.max(0, Math.floor(scrollTop / DIFF_ROW_HEIGHT) - DIFF_ROW_OVERSCAN);
  const endIdx = Math.min(total, startIdx + Math.ceil(viewportHeight / DIFF_ROW_HEIGHT) + DIFF_ROW_OVERSCAN * 2);
  const topPad = startIdx * DIFF_ROW_HEIGHT;
  const bottomPad = Math.max(0, (total - endIdx) * DIFF_ROW_HEIGHT);
  const windowEntries = visibleEntries.slice(startIdx, endIdx);

  const selectable = useMemo(() => new Set(selectableSyncEntries(summary?.entries ?? [], direction).map((entry) => entry.relPath)), [summary, direction]);
  const planned = useMemo(() => selectedSyncEntries(summary?.entries ?? [], direction, selection), [summary, direction, selection]);
  const allSelected = selectable.size > 0 && planned.length === selectable.size;
  const chooseDirection = (next: SyncDirection) => {
    if (next === direction) return;
    setDirection(next);
    setSelection(new Set());
  };

  const handleExecute = async () => {
    if (loading || running || planned.length === 0) return;
    setRunning(true);
    setError('');
    try {
      const tasks = await api.executeSyncPlan(
        leftTab.endpointId,
        leftTab.path,
        rightTab.endpointId,
        rightTab.path,
        direction,
        planned,
        preferSnapshotDownload,
        serverToServer,
      );
      onSyncStarted(tasks.length);
      onClose();
    } catch (err) {
      setError(String(err));
    } finally {
      setRunning(false);
    }
  };

  return (
    <div
      className="fixed inset-0 flex items-center justify-center z-50 p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
      onClick={onClose}
    >
      <div
        ref={containerRef}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-5xl h-[620px] bg-[var(--bg-surface)] border border-[var(--border-strong)] rounded-lg shadow-2xl flex flex-col overflow-hidden text-[var(--text-primary)]"
      >
        {/* Header */}
        <div className="flex items-center justify-between px-4 py-2.5 border-b border-[var(--border-subtle)]">
          <div className="flex items-center gap-2 text-sm font-semibold">
            <GitCompare className="w-4 h-4 text-[var(--text-muted)]" />
            <span>{t('syncTitle')}</span>
          </div>
          <button onClick={onClose} className="p-1 text-[var(--text-muted)] hover:text-[var(--text-primary)]">
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Endpoints Summary & Controls */}
        <div className="px-4 py-2 bg-[var(--bg-canvas)] border-b border-[var(--border-subtle)] space-y-2 text-xs">
          <div className="grid grid-cols-2 gap-3 font-mono">
            <div className="px-2.5 py-1.5 rounded-md bg-[var(--bg-surface)] border border-[var(--border-subtle)] truncate">
              <span className="text-[var(--text-muted)] mr-1.5">{t('syncLeftTag')}</span>
              {leftTab.endpointId === 'local' ? t('localTabTitle') : leftTab.title}:{leftTab.path}
            </div>
            <div className="px-2.5 py-1.5 rounded-md bg-[var(--bg-surface)] border border-[var(--border-subtle)] truncate">
              <span className="text-[var(--text-muted)] mr-1.5">{t('syncRightTag')}</span>
              {rightTab.endpointId === 'local' ? t('localTabTitle') : rightTab.title}:{rightTab.path}
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1 p-0.5 rounded-lg bg-[var(--bg-surface)] border border-[var(--border-subtle)]">
              <button
                onClick={() => chooseDirection('left_to_right')}
                disabled={running}
                className={`px-2.5 py-1 rounded-md flex items-center gap-1 transition-colors ${
                  direction === 'left_to_right'
                    ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                }`}
              >
                <ArrowRight className="w-3.5 h-3.5" />
                {t('syncL2R')}
              </button>
              <button
                onClick={() => chooseDirection('right_to_left')}
                disabled={running}
                className={`px-2.5 py-1 rounded-md flex items-center gap-1 transition-colors ${
                  direction === 'right_to_left'
                    ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                }`}
              >
                <ArrowLeft className="w-3.5 h-3.5" />
                {t('syncR2L')}
              </button>
              <button
                onClick={() => chooseDirection('bidirectional')}
                disabled={running}
                className={`px-2.5 py-1 rounded-md flex items-center gap-1 transition-colors ${
                  direction === 'bidirectional'
                    ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                }`}
              >
                <ArrowLeftRight className="w-3.5 h-3.5" />
                {t('syncBi')}
              </button>
            </div>

            <div className="flex items-center gap-3 text-[var(--text-secondary)]">
              <label className="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={compareHash} disabled={running} onChange={(e) => setCompareHash(e.target.checked)} />
                {t('syncCompareHash')}
              </label>
              <label className="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={recursive} disabled={running} onChange={(e) => setRecursive(e.target.checked)} />
                {t('syncRecursive')}
              </label>
              <label className="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={showSame} onChange={(e) => setShowSame(e.target.checked)} />
                {t('syncShowSame')}
              </label>
              <button
                onClick={() => void runCompare()}
                disabled={running}
                className="px-2 py-1 rounded bg-[var(--bg-elevated)] hover:opacity-90 flex items-center gap-1"
              >
                <RefreshCw className={`w-3 h-3 ${loading ? 'animate-spin' : ''}`} />
                {t('syncRescan')}
              </button>
            </div>
          </div>
        </div>

        {/* Error */}
        {error && (
          <div className="px-4 py-2 text-xs bg-rose-500/15 text-rose-600 dark:text-rose-300 border-b border-rose-500/30">
            {error}
          </div>
        )}

        {/* Diff Table */}
        <div
          ref={scrollRef}
          onScroll={onScroll}
          className="flex-1 overflow-auto bg-[var(--bg-canvas)]"
        >
          <table className="w-full text-xs border-collapse">
            <thead className="sticky top-0 bg-[var(--bg-surface)] text-[var(--text-muted)] text-left border-b border-[var(--border-subtle)]">
              <tr>
                <th className="py-1.5 pl-3 w-8">
                  <input
                    type="checkbox"
                    aria-label={t('syncSelectAll')}
                    checked={allSelected}
                    ref={(input) => { if (input) input.indeterminate = planned.length > 0 && !allSelected; }}
                    disabled={loading || running || selectable.size === 0}
                    onChange={(e) => setSelection(e.target.checked ? new Set(selectable) : new Set())}
                  />
                </th>
                <th className="py-1.5 px-3 font-medium">{t('syncColPath')}</th>
                <th className="py-1.5 px-2 font-medium w-28">{t('syncColStatus')}</th>
                <th className="py-1.5 px-2 font-medium w-32 text-right">{t('syncColLeft')}</th>
                <th className="py-1.5 px-2 font-medium w-32 text-right">{t('syncColRight')}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--border-subtle)]/60">
              {topPad > 0 && (
                <tr style={{ height: `${topPad}px` }} aria-hidden="true">
                  <td colSpan={5} />
                </tr>
              )}
              {windowEntries.map((item) => {
                const m = statusMeta(item.status);
                return (
                  <tr key={item.relPath} style={{ height: `${DIFF_ROW_HEIGHT}px` }} className="hover:bg-[var(--bg-hover)]">
                    <td className="py-1 pl-3">
                      {selectable.has(item.relPath) && (
                        <input
                          type="checkbox"
                          aria-label={t('syncSelectPath', { path: item.relPath })}
                          checked={selection.has(item.relPath)}
                          disabled={loading || running}
                          onChange={(e) => {
                            const checked = e.target.checked;
                            setSelection((prev) => {
                              const next = new Set(prev);
                              if (checked) next.add(item.relPath);
                              else next.delete(item.relPath);
                              return next;
                            });
                          }}
                        />
                      )}
                    </td>
                    <td className="py-1.5 px-3 font-mono text-[var(--text-primary)] truncate max-w-0">
                      {item.isDir && !item.typeConflict ? `${item.relPath}/` : item.relPath}
                    </td>
                    <td className="py-1.5 px-2">
                      <span className="px-1.5 py-0.5 text-[10px] rounded border bg-[var(--bg-elevated)] border-[var(--border-subtle)] text-[var(--text-secondary)] inline-flex items-center gap-1.5">
                        {m.dot && <span className="w-1.5 h-1.5 rounded-full" style={{ backgroundColor: m.dot }} />}
                        {t(m.key)}
                      </span>
                    </td>
                    <td className="py-1.5 px-2 text-right font-mono text-[11px] text-[var(--text-muted)]">
                      {item.leftPath ? (
                        <div>
                          <div>{item.isDir ? '<DIR>' : formatBytes(item.leftSize)}</div>
                          <div className="text-[10px] opacity-70">{formatTime(item.leftModTime)}</div>
                        </div>
                      ) : (
                        '-'
                      )}
                    </td>
                    <td className="py-1.5 px-2 text-right font-mono text-[11px] text-[var(--text-muted)]">
                      {item.rightPath ? (
                        <div>
                          <div>{item.isDir ? '<DIR>' : formatBytes(item.rightSize)}</div>
                          <div className="text-[10px] opacity-70">{formatTime(item.rightModTime)}</div>
                        </div>
                      ) : (
                        '-'
                      )}
                    </td>
                  </tr>
                );
              })}
              {bottomPad > 0 && (
                <tr style={{ height: `${bottomPad}px` }} aria-hidden="true">
                  <td colSpan={5} />
                </tr>
              )}
              {!loading && visibleEntries.length === 0 && (
                <tr>
                  <td colSpan={5} className="py-12 text-center text-[var(--text-muted)]">
                    {summary ? t('syncAllSame') : t('syncScanning')}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>

        {/* Footer */}
        <div className="flex items-center justify-between px-4 py-2 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs">
          <div className="text-[var(--text-muted)]">
            {summary &&
              t('syncFooter', {
                total: summary.total,
                leftOnly: summary.leftOnly,
                rightOnly: summary.rightOnly,
                leftNewer: summary.leftNewer,
                rightNewer: summary.rightNewer,
                same: summary.same,
              })}
          </div>
          <div className="flex items-center gap-2">
            <button
              onClick={onClose}
              className="px-3 py-1.5 rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:opacity-90"
            >
              {t('syncClose')}
            </button>
            <button
              disabled={loading || running || planned.length === 0}
              onClick={handleExecute}
              className="px-4 py-1.5 rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white font-medium disabled:opacity-40 flex items-center gap-1.5"
            >
              <Play className="w-3.5 h-3.5" />
              {running ? t('syncEnqueuing') : t('syncExecute', { count: planned.length })}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};
