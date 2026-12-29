import React, { useEffect, useRef, useState } from 'react';
import { ShieldAlert, ShieldCheck } from 'lucide-react';
import type { AgentApprovalPrompt } from '../types/models';
import { useModalA11y } from '../utils/useModalA11y';
import { useI18n } from '../i18n';

interface AgentApprovalDialogProps {
  prompt: AgentApprovalPrompt;
  onResolve: (approvalId: string, decision: 'approve_once' | 'approve_session' | 'deny') => void;
}

export const AgentApprovalDialog: React.FC<AgentApprovalDialogProps> = ({ prompt, onResolve }) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  const [remainingSec, setRemainingSec] = useState(() =>
    Math.max(0, Math.round(prompt.deadlineUnix - Date.now() / 1000)),
  );

  useModalA11y(containerRef, () => onResolve(prompt.id, 'deny'));

  useEffect(() => {
    const tick = () => {
      const next = Math.max(0, Math.round(prompt.deadlineUnix - Date.now() / 1000));
      setRemainingSec(next);
    };
    tick();
    const timer = window.setInterval(tick, 1000);
    return () => window.clearInterval(timer);
  }, [prompt.deadlineUnix]);

  const isHighRisk = prompt.riskLevel === 'high';
  const detailEntries = prompt.details ? Object.entries(prompt.details) : [];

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
          <div className="flex items-center gap-2 text-xs font-semibold">
            {isHighRisk ? (
              <ShieldAlert className="w-4 h-4 text-[var(--status-warn)] shrink-0" />
            ) : (
              <ShieldCheck className="w-4 h-4 text-[var(--text-muted)] shrink-0" />
            )}
            <span>{t('agentApprovalTitle')}</span>
          </div>
          <span className="font-mono tabular-nums text-[11px] text-[var(--text-muted)]">
            {remainingSec}s
          </span>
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
