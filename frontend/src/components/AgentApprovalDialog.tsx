import React, { useEffect, useMemo, useRef, useState } from 'react';
import { ChevronLeft, ChevronRight, ShieldAlert, ShieldCheck } from 'lucide-react';
import type { AgentApprovalPrompt } from '../types/models';
import { useModalA11y } from '../utils/useModalA11y';
import { useI18n } from '../i18n';

interface AgentApprovalDialogProps {
  prompts: AgentApprovalPrompt[];
  onResolve: (approvalId: string, decision: 'approve_once' | 'approve_session' | 'deny') => void;
}

export const AgentApprovalDialog: React.FC<AgentApprovalDialogProps> = ({ prompts, onResolve }) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  const [selectedId, setSelectedId] = useState<string>(() => prompts[0]?.id ?? '');

  const currentIdx = useMemo(() => {
    if (prompts.length === 0) return -1;
    const idx = prompts.findIndex((p) => p.id === selectedId);
    return idx >= 0 ? idx : 0;
  }, [prompts, selectedId]);

  const prompt = currentIdx >= 0 ? prompts[currentIdx] : undefined;

  useEffect(() => {
    if (prompt && prompt.id !== selectedId) {
      setSelectedId(prompt.id);
    }
  }, [prompt, selectedId]);

  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
  useEffect(() => {
    const timer = window.setInterval(() => {
      setNowSec(Math.floor(Date.now() / 1000));
    }, 1000);
    return () => window.clearInterval(timer);
  }, []);

  useModalA11y(containerRef, () => {
    if (prompt) onResolve(prompt.id, 'deny');
  });

  if (!prompt) return null;

  const remainingSec = Math.max(0, Math.round(prompt.deadlineUnix - nowSec));
  const isHighRisk = prompt.riskLevel === 'high';
  const detailEntries = prompt.details ? Object.entries(prompt.details) : [];
  const totalCount = prompts.length;

  const goRelative = (delta: number) => {
    if (totalCount <= 1) return;
    const nextIdx = (currentIdx + delta + totalCount) % totalCount;
    setSelectedId(prompts[nextIdx].id);
  };

  return (
    <div
      className="fixed inset-0 z-[70] flex items-center justify-center p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
    >
      <div
        ref={containerRef}
        role="dialog"
        aria-modal="true"
        aria-label={t('agentApprovalTitle')}
        className="w-full max-w-md rounded-xl bg-[var(--bg-popover)] border border-[var(--border-strong)] shadow-2xl overflow-hidden text-[var(--text-primary)]"
      >
        <div className="h-11 px-4 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)] flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-xs font-semibold min-w-0">
            {isHighRisk ? (
              <ShieldAlert className="w-4 h-4 text-[var(--status-warn)] shrink-0" />
            ) : (
              <ShieldCheck className="w-4 h-4 text-[var(--text-muted)] shrink-0" />
            )}
            <span className="truncate">{t('agentApprovalTitle')}</span>
          </div>

          <div className="flex items-center gap-2 shrink-0">
            {totalCount > 1 && (
              <div className="inline-flex items-center gap-0.5 rounded-md bg-[var(--bg-canvas)] border border-[var(--border-subtle)] px-1 py-0.5">
                <button
                  type="button"
                  onClick={() => goRelative(-1)}
                  title={t('agentApprovalPrev')}
                  aria-label={t('agentApprovalPrev')}
                  className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <ChevronLeft className="w-3 h-3" />
                </button>
                <span className="px-1 font-mono tabular-nums text-[10.5px] text-[var(--text-secondary)]">
                  {t('agentApprovalQueue', { current: currentIdx + 1, total: totalCount })}
                </span>
                <button
                  type="button"
                  onClick={() => goRelative(1)}
                  title={t('agentApprovalNext')}
                  aria-label={t('agentApprovalNext')}
                  className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <ChevronRight className="w-3 h-3" />
                </button>
              </div>
            )}
            <span className="font-mono tabular-nums text-[11px] text-[var(--text-muted)]">
              {remainingSec}s
            </span>
          </div>
        </div>

        <div className="p-4 space-y-3 text-xs">
          <p className="text-[var(--text-secondary)] leading-relaxed">
            {t('agentApprovalDesc', { requester: prompt.requester, tool: prompt.toolName })}
          </p>

          <div className="inset-group">
            <div className="px-3 py-2 flex items-center justify-between gap-3">
              <span className="text-[var(--text-muted)] shrink-0">{t('agentApprovalRequester')}</span>
              <span className="font-mono text-[var(--text-primary)] truncate">{prompt.requester}</span>
            </div>
            <div className="px-3 py-2 flex items-center justify-between gap-3">
              <span className="text-[var(--text-muted)] shrink-0">{t('agentApprovalTool')}</span>
              <span className="font-mono text-[var(--text-primary)] truncate">{prompt.toolName}</span>
            </div>
            {prompt.endpointId && (
              <div className="px-3 py-2 flex items-center justify-between gap-3">
                <span className="text-[var(--text-muted)] shrink-0">{t('agentApprovalEndpoint')}</span>
                <span className="font-mono text-[var(--text-primary)] truncate">{prompt.endpointId}</span>
              </div>
            )}
            {prompt.pathSummary && (
              <div className="px-3 py-2 flex items-start justify-between gap-3">
                <span className="text-[var(--text-muted)] shrink-0">{t('agentApprovalPath')}</span>
                <span className="font-mono text-[11px] text-[var(--text-primary)] break-all text-right">
                  {prompt.pathSummary}
                </span>
              </div>
            )}
            {detailEntries.slice(0, 4).map(([k, v]) => (
              <div key={k} className="px-3 py-1.5 flex items-start justify-between gap-3 text-[11px]">
                <span className="text-[var(--text-muted)] font-mono shrink-0">{k}</span>
                <span className="font-mono text-[var(--text-secondary)] break-all text-right">
                  {typeof v === 'string' ? v : JSON.stringify(v)}
                </span>
              </div>
            ))}
          </div>

          <div className="flex items-center justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => onResolve(prompt.id, 'deny')}
              className="h-8 px-3 rounded-md bg-[var(--bg-elevated)] hover:opacity-90 border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
            >
              {t('agentApprovalDeny')}
            </button>
            <button
              type="button"
              onClick={() => onResolve(prompt.id, 'approve_session')}
              className="h-8 px-3 rounded-md bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] border border-[var(--border-strong)] text-[var(--text-primary)]"
            >
              {t('agentApprovalSession')}
            </button>
            <button
              type="button"
              onClick={() => onResolve(prompt.id, 'approve_once')}
              className="h-8 px-3.5 rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white font-medium"
            >
              {t('agentApprovalOnce')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};
