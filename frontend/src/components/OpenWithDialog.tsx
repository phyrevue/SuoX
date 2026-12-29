import React, { useRef, useState } from 'react';
import { AppWindow, Check, FileCode2, Terminal, X } from 'lucide-react';
import type { EditorCandidate } from '../types/models';
import { useModalA11y } from '../utils/useModalA11y';
import { useI18n } from '../i18n';

interface OpenWithDialogProps {
  fileName: string;
  isNoExtension: boolean;
  defaultCommand: string;
  candidates: EditorCandidate[];
  onConfirm: (command: string, remember: boolean) => void;
  onCancel: () => void;
}

export const OpenWithDialog: React.FC<OpenWithDialogProps> = ({
  fileName,
  isNoExtension,
  defaultCommand,
  candidates,
  onConfirm,
  onCancel,
}) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLFormElement>(null);
  useModalA11y(containerRef, onCancel);

  const editors = candidates.filter((c) => c.category !== 'app');
  const apps = candidates.filter((c) => c.category === 'app');
  const trimmedDefault = defaultCommand.trim();
  const initialCmd = trimmedDefault || editors[0]?.command || 'xdg-open';

  const [selectedCmd, setSelectedCmd] = useState(initialCmd);
  const [customCmd, setCustomCmd] = useState(
    trimmedDefault && !candidates.some((c) => c.command === trimmedDefault) ? trimmedDefault : '',
  );
  const [remember, setRemember] = useState(false);

  const effectiveCmd = customCmd.trim() || selectedCmd;

  const submit = (cmdOverride?: string) => {
    const cmd = (cmdOverride ?? effectiveCmd).trim();
    if (!cmd) return;
    onConfirm(cmd, remember);
  };

  return (
    <div
      className="fixed inset-0 flex items-center justify-center z-50 p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
      onClick={onCancel}
    >
      <form
        ref={containerRef}
        onClick={(e) => e.stopPropagation()}
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
        className="w-full max-w-md bg-[var(--bg-popover)] border border-[var(--border-strong)] rounded-xl shadow-2xl p-4 space-y-3 text-[var(--text-primary)]"
      >
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-sm font-semibold min-w-0">
            <AppWindow className="w-4 h-4 text-[var(--text-muted)] shrink-0" />
            <span>{t('dlgOpenWithTitle')}</span>
          </div>
          <button
            type="button"
            onClick={onCancel}
            className="text-[var(--text-muted)] hover:text-[var(--text-primary)] shrink-0"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="space-y-1.5">
          <div className="text-xs text-[var(--text-muted)]">
            {isNoExtension ? t('dlgOpenWithNoExtHint') : t('dlgOpenWithHint')}
          </div>
          <div className="px-2.5 py-1.5 rounded-md bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono text-xs text-[var(--text-primary)] truncate">
            {fileName}
          </div>
        </div>

        {/* Detected local apps list */}
        <div className="max-h-56 overflow-y-auto rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] divide-y divide-[var(--border-subtle)]">
          {editors.length > 0 && (
            <div className="p-1.5 space-y-0.5">
              <div className="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
                {t('dlgOpenWithEditors')}
              </div>
              {editors.map((item) => {
                const active = !customCmd.trim() && selectedCmd === item.command;
                return (
                  <button
                    key={item.command}
                    type="button"
                    onClick={() => {
                      setCustomCmd('');
                      setSelectedCmd(item.command);
                    }}
                    onDoubleClick={() => submit(item.command)}
                    className={`w-full px-2 py-1.5 rounded text-xs flex items-center justify-between gap-2 transition-colors ${
                      active
                        ? 'bg-[var(--accent-soft)] text-[var(--text-primary)] font-medium ring-1 ring-inset ring-[var(--accent)]/50'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    <span className="flex items-center gap-2 min-w-0">
                      <FileCode2 className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                      <span className="truncate">{item.name}</span>
                    </span>
                    <span className="flex items-center gap-1.5 shrink-0">
                      <span className="text-[10px] font-mono text-[var(--text-muted)]">{item.command}</span>
                      {active && <Check className="w-3.5 h-3.5 text-[var(--accent-text)]" />}
                    </span>
                  </button>
                );
              })}
            </div>
          )}

          {apps.length > 0 && (
            <div className="p-1.5 space-y-0.5">
              <div className="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
                {t('dlgOpenWithApps')}
              </div>
              {apps.map((item) => {
                const active = !customCmd.trim() && selectedCmd === item.command;
                return (
                  <button
                    key={item.command}
                    type="button"
                    onClick={() => {
                      setCustomCmd('');
                      setSelectedCmd(item.command);
                    }}
                    onDoubleClick={() => submit(item.command)}
                    className={`w-full px-2 py-1.5 rounded text-xs flex items-center justify-between gap-2 transition-colors ${
                      active
                        ? 'bg-blue-500/15 text-[var(--text-primary)] font-medium ring-1 ring-inset ring-blue-500/50'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    <span className="flex items-center gap-2 min-w-0">
                      <AppWindow className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                      <span className="truncate">{item.name}</span>
                    </span>
                    <span className="flex items-center gap-1.5 shrink-0">
                      <span className="text-[10px] font-mono text-[var(--text-muted)]">{item.command}</span>
                      {active && <Check className="w-3.5 h-3.5 text-blue-500" />}
                    </span>
                  </button>
                );
              })}
            </div>
          )}

          <div className="p-1.5">
            <button
              type="button"
              onClick={() => {
                setCustomCmd('');
                setSelectedCmd('xdg-open');
              }}
              onDoubleClick={() => submit('xdg-open')}
              className={`w-full px-2 py-1.5 rounded text-xs flex items-center justify-between gap-2 transition-colors ${
                !customCmd.trim() && selectedCmd === 'xdg-open'
                  ? 'bg-blue-500/15 text-[var(--text-primary)] font-medium ring-1 ring-inset ring-blue-500/50'
                  : 'text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
              }`}
            >
              <span className="truncate">{t('dlgOpenWithSystemXdg')}</span>
              {!customCmd.trim() && selectedCmd === 'xdg-open' && <Check className="w-3.5 h-3.5 text-blue-500 shrink-0" />}
            </button>
          </div>
        </div>

        {/* Custom command input */}
        <div className="space-y-1">
          <label className="flex items-center gap-1.5 text-[11px] text-[var(--text-muted)]">
            <Terminal className="w-3.5 h-3.5" />
            <span>{t('dlgOpenWithCustomLabel')}</span>
          </label>
          <input
            value={customCmd}
            onChange={(e) => setCustomCmd(e.target.value)}
            placeholder={t('dlgOpenWithCustomPh')}
            className="w-full h-7 px-2.5 text-xs font-mono rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] focus:outline-none focus:border-blue-500"
          />
        </div>

        {/* Remember checkbox */}
        <label className="flex items-center gap-2 text-xs text-[var(--text-secondary)] cursor-pointer select-none">
          <input
            type="checkbox"
            checked={remember}
            onChange={(e) => setRemember(e.target.checked)}
            className="rounded accent-blue-600"
          />
          <span>{isNoExtension ? t('dlgOpenWithRememberNoExt') : t('dlgOpenWithSetDefault')}</span>
        </label>

        <div className="flex justify-end gap-2 pt-1">
          <button
            type="button"
            onClick={onCancel}
            className="px-3 py-1 text-xs rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:opacity-90"
          >
            {t('dlgCancel')}
          </button>
          <button
            type="submit"
            disabled={!effectiveCmd}
            className="px-4 py-1.5 text-xs font-medium rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white disabled:opacity-40"
          >
            {t('dlgOpenWithOpen')}
          </button>
        </div>
      </form>
    </div>
  );
};
