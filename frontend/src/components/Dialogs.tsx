import React, { useEffect, useRef, useState } from 'react';
import { AlertTriangle, Archive, HardDrive, KeyRound, Search, Server, ShieldAlert, Trash2, X } from 'lucide-react';
import type { HostKeyError, Site } from '../types/models';
import {
  ARCHIVE_FORMATS,
  type ArchiveFormat,
  applyArchiveExtension,
  defaultArchiveBaseName,
} from '../utils/archive';
import { useModalA11y } from '../utils/useModalA11y';
import { useI18n } from '../i18n';

const dialogClass =
  'w-full bg-[var(--bg-popover)] border border-[var(--border-strong)] rounded-xl shadow-2xl p-4 space-y-3 text-[var(--text-primary)]';

export const InputDialog: React.FC<{
  title: string;
  placeholder: string;
  initialValue?: string;
  selectStem?: boolean;
  onConfirm: (value: string) => void;
  onCancel: () => void;
}> = ({ title, placeholder, initialValue = '', selectStem = false, onConfirm, onCancel }) => {
  const { t } = useI18n();
  const [val, setVal] = useState(initialValue);
  const inputRef = useRef<HTMLInputElement>(null);
  const containerRef = useRef<HTMLFormElement>(null);
  useModalA11y(containerRef, onCancel);

  useEffect(() => {
    const el = inputRef.current;
    if (!el) return;
    el.focus();
    if (!initialValue) return;
    if (selectStem) {
      const dot = initialValue.lastIndexOf('.');
      if (dot > 0) {
        el.setSelectionRange(0, dot);
        return;
      }
    }
    el.select();
  }, [initialValue, selectStem]);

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
          if (val.trim()) onConfirm(val.trim());
        }}
        className={`max-w-md ${dialogClass}`}
      >
        <div className="flex items-center justify-between text-sm font-semibold">
          <span>{title}</span>
          <button type="button" onClick={onCancel} className="text-[var(--text-muted)] hover:text-[var(--text-primary)]">
            <X className="w-4 h-4" />
          </button>
        </div>
        <input
          ref={inputRef}
          type="text"
          autoFocus
          value={val}
          onChange={(e) => setVal(e.target.value)}
          placeholder={placeholder}
          className="w-full h-8 px-3 text-xs font-mono rounded-lg bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] focus:outline-none focus:border-[var(--accent)]"
        />
        <div className="flex justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            className="px-3 py-1.5 text-xs rounded-md bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
          >
            {t('dlgCancel')}
          </button>
          <button
            type="submit"
            disabled={!val.trim()}
            className="px-4 py-1.5 text-xs font-medium rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white disabled:opacity-40"
          >
            {t('dlgConfirm')}
          </button>
        </div>
      </form>
    </div>
  );
};

export const ConfirmDeleteDialog: React.FC<{
  names: string[];
  onConfirm: () => void;
  onCancel: () => void;
}> = ({ names, onConfirm, onCancel }) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  useModalA11y(containerRef, onCancel);

  return (
    <div
      className="fixed inset-0 flex items-center justify-center z-50 p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
      onClick={onCancel}
    >
      <div ref={containerRef} onClick={(e) => e.stopPropagation()} className={`max-w-md ${dialogClass}`}>
        <div className="flex items-center gap-2 text-sm font-semibold text-rose-600 dark:text-rose-400">
          <Trash2 className="w-4 h-4" />
          <span>{t('dlgDeleteTitle')}</span>
        </div>
        <p className="text-xs text-[var(--text-secondary)]">{t('dlgDeleteMsg', { count: names.length })}</p>
        <div className="max-h-28 overflow-auto p-2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[11px] font-mono text-[var(--text-muted)] space-y-0.5">
          {names.slice(0, 12).map((n) => (
            <div key={n} className="truncate">
              {n}
            </div>
          ))}
          {names.length > 12 && <div>... (+{names.length - 12})</div>}
        </div>
        <div className="flex justify-end gap-2">
          <button
            autoFocus
            onClick={onCancel}
            className="px-3 py-1 text-xs rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:opacity-90"
          >
            {t('dlgCancel')}
          </button>
          <button onClick={onConfirm} className="px-4 py-1 text-xs rounded bg-rose-600 hover:bg-rose-500 text-white">
            {t('dlgDeleteConfirm')}
          </button>
        </div>
      </div>
    </div>
  );
};

export const CompressDialog: React.FC<{
  entries: ReadonlyArray<{ name: string; isDir?: boolean }>;
  currentDirName?: string;
  onConfirm: (archiveName: string, format: ArchiveFormat) => void;
  onCancel: () => void;
}> = ({ entries, currentDirName, onConfirm, onCancel }) => {
  const { t } = useI18n();
  const [format, setFormat] = useState<ArchiveFormat>('tar.gz');
  const [name, setName] = useState<string>(() =>
    applyArchiveExtension(defaultArchiveBaseName(entries, currentDirName), 'tar.gz'),
  );
  const inputRef = useRef<HTMLInputElement>(null);
  const containerRef = useRef<HTMLFormElement>(null);
  useModalA11y(containerRef, onCancel);

  useEffect(() => {
    const el = inputRef.current;
    if (!el) return;
    el.focus();
    const suffix = `.${format}`;
    if (el.value.toLowerCase().endsWith(suffix) && el.value.length > suffix.length) {
      el.setSelectionRange(0, el.value.length - suffix.length);
    } else {
      el.select();
    }
    // Only pre-select on mount.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const handleSelectFormat = (nextFormat: ArchiveFormat) => {
    setFormat(nextFormat);
    setName((prev) => {
      const base = prev.trim() || defaultArchiveBaseName(entries, currentDirName);
      return applyArchiveExtension(base, nextFormat);
    });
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
          const finalName = applyArchiveExtension(name, format);
          if (finalName) onConfirm(finalName, format);
        }}
        className={`max-w-md ${dialogClass}`}
      >
        <div className="flex items-center justify-between text-sm font-semibold">
          <div className="flex items-center gap-2">
            <Archive className="w-4 h-4 text-[var(--text-muted)]" />
            <span>{t('dlgCompressTitle')}</span>
          </div>
          <button type="button" onClick={onCancel} className="text-[var(--text-muted)] hover:text-[var(--text-primary)]">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="space-y-1.5">
          <label className="block text-[11px] font-medium text-[var(--text-secondary)]">
            {t('dlgCompressNameLabel')}
          </label>
          <input
            ref={inputRef}
            type="text"
            autoFocus
            value={name}
            onChange={(e) => setName(e.target.value)}
            className="w-full h-8 px-3 text-xs font-mono rounded bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] focus:outline-none focus:border-blue-500"
          />
        </div>

        <div className="space-y-1.5">
          <div className="text-[11px] font-medium text-[var(--text-secondary)]">
            {t('dlgCompressFormatLabel')}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {ARCHIVE_FORMATS.map((fmt) => {
              const active = format === fmt;
              return (
                <button
                  key={fmt}
                  type="button"
                  onClick={() => handleSelectFormat(fmt)}
                  className={`px-2.5 py-1 text-xs font-mono rounded-md border transition-colors ${
                    active
                      ? 'bg-[var(--accent-solid)] border-transparent text-white'
                      : 'bg-[var(--bg-elevated)] border-[var(--border-subtle)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
                  }`}
                >
                  .{fmt}
                </button>
              );
            })}
          </div>
        </div>

        <div className="space-y-1">
          <div className="text-[11px] text-[var(--text-muted)]">
            {t('dlgCompressItemsSummary', { count: entries.length })}
          </div>
          <div className="max-h-24 overflow-auto p-2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[11px] font-mono text-[var(--text-muted)] space-y-0.5">
            {entries.slice(0, 6).map((ent) => (
              <div key={ent.name} className="truncate">
                {ent.name}
                {ent.isDir ? '/' : ''}
              </div>
            ))}
            {entries.length > 6 && <div>... (+{entries.length - 6})</div>}
          </div>
        </div>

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
            disabled={!name.trim()}
            className="px-4 py-1.5 text-xs font-medium rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white disabled:opacity-40"
          >
            {t('dlgCompressConfirm')}
          </button>
        </div>
      </form>
    </div>
  );
};

export const HostKeyDialog: React.FC<{
  prompt: HostKeyError;
  onTrust: () => void;
  onCancel: () => void;
}> = ({ prompt, onTrust, onCancel }) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  useModalA11y(containerRef, onCancel);
  const isMismatch = prompt.status === 'mismatch';

  return (
    <div
      className="fixed inset-0 flex items-center justify-center z-50 p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
    >
      <div ref={containerRef} className={`max-w-lg ${dialogClass}`}>
        <div className="flex items-center gap-2 text-sm font-semibold">
          {isMismatch ? (
            <>
              <ShieldAlert className="w-5 h-5 text-rose-500" />
              <span className="text-rose-600 dark:text-rose-400">{t('hkMismatchTitle')}</span>
            </>
          ) : (
            <>
              <AlertTriangle className="w-5 h-5 text-amber-500" />
              <span>{t('hkUntrustedTitle')}</span>
            </>
          )}
        </div>

        <div className="text-xs text-[var(--text-secondary)] space-y-2 bg-[var(--bg-canvas)] p-3 rounded border border-[var(--border-subtle)] font-mono">
          <div>
            {t('hkHost')}: {prompt.host}:{prompt.port}
          </div>
          <div>
            {t('hkAlgo')}: {prompt.keyType}
          </div>
          <div className="break-all text-amber-600 dark:text-amber-300">SHA-256: {prompt.fingerprint}</div>
        </div>

        <p className="text-xs text-[var(--text-muted)]">{isMismatch ? t('hkMismatchDesc') : t('hkUntrustedDesc')}</p>

        <div className="flex justify-end gap-2">
          <button
            onClick={onCancel}
            className="px-3 py-1 text-xs rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:opacity-90"
          >
            {t('dlgCancel')}
          </button>
          {!isMismatch && (
            <button onClick={onTrust} className="px-4 py-1 text-xs rounded bg-emerald-600 hover:bg-emerald-500 text-white">
              {t('hkTrustBtn')}
            </button>
          )}
        </div>
      </div>
    </div>
  );
};

export const VaultUnlockModal: React.FC<{
  hasVaultFile: boolean;
  onUnlock: (password: string) => Promise<void>;
  onSkip: () => void;
}> = ({ hasVaultFile, onUnlock, onSkip }) => {
  const { t } = useI18n();
  const [pwd, setPwd] = useState('');
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);
  const containerRef = useRef<HTMLFormElement>(null);
  useModalA11y(containerRef, onSkip);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!pwd) return;
    setBusy(true);
    setErr('');
    try {
      await onUnlock(pwd);
    } catch (e2) {
      setErr(String(e2));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="fixed inset-0 flex items-center justify-center z-50 p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
    >
      <form ref={containerRef} onSubmit={submit} className={`max-w-md ${dialogClass}`}>
        <div className="flex items-center gap-2 text-sm font-semibold">
          <KeyRound className="w-4 h-4 text-amber-500" />
          {hasVaultFile ? t('vaultUnlockTitle') : t('vaultInitTitle')}
        </div>
        <p className="text-xs text-[var(--text-muted)]">{t('vaultDesc')}</p>
        <input
          type="password"
          autoFocus
          value={pwd}
          onChange={(e) => setPwd(e.target.value)}
          placeholder={hasVaultFile ? t('vaultPhUnlock') : t('vaultPhInit')}
          className="w-full px-3 py-1.5 text-xs rounded bg-[var(--bg-input)] border border-[var(--border-strong)] focus:outline-none focus:border-blue-500"
        />
        {err && <div className="text-xs text-rose-500">{err}</div>}
        <div className="flex justify-end gap-2">
          <button
            type="button"
            onClick={onSkip}
            className="px-3 py-1 text-xs rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
          >
            {t('vaultSkip')}
          </button>
          <button
            type="submit"
            disabled={busy || !pwd}
            className="px-4 py-1.5 text-xs font-medium rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white disabled:opacity-50"
          >
            {busy ? t('vaultBusy') : hasVaultFile ? t('vaultBtnUnlock') : t('vaultBtnInit')}
          </button>
        </div>
      </form>
    </div>
  );
};

export const CommandPalette: React.FC<{
  sites: Site[];
  activeSide: 'left' | 'right';
  onClose: () => void;
  onOpenLocal: () => void;
  onConnectSite: (site: Site) => void;
  onOpenSiteManager: () => void;
}> = ({ sites, activeSide, onClose, onOpenLocal, onConnectSite, onOpenSiteManager }) => {
  const { t } = useI18n();
  const [q, setQ] = useState('');
  const containerRef = useRef<HTMLDivElement>(null);
  useModalA11y(containerRef, onClose);
  const needle = q.trim().toLowerCase();
  const filtered = sites.filter(
    (s) =>
      s.name.toLowerCase().includes(needle) ||
      s.host.toLowerCase().includes(needle) ||
      s.username.toLowerCase().includes(needle),
  );

  return (
    <div
      className="fixed inset-0 flex items-start justify-center pt-24 z-50 p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
      onClick={onClose}
    >
      <div
        ref={containerRef}
        className="w-full max-w-lg bg-[var(--bg-popover)] border border-[var(--border-strong)] rounded-xl shadow-2xl overflow-hidden text-[var(--text-primary)]"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center gap-2 px-3 py-2.5 border-b border-[var(--border-subtle)]">
          <Search className="w-4 h-4 text-[var(--text-muted)]" />
          <input
            autoFocus
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder={activeSide === 'left' ? t('palettePlaceholderLeft') : t('palettePlaceholderRight')}
            className="flex-1 bg-transparent text-xs focus:outline-none"
          />
          <button onClick={onClose} className="text-[var(--text-muted)] hover:text-[var(--text-primary)]">
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className="max-h-72 overflow-auto divide-y divide-[var(--border-subtle)] text-xs">
          <button
            onClick={() => {
              onOpenLocal();
              onClose();
            }}
            className="w-full px-3 py-2 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left"
          >
            <HardDrive className="w-4 h-4 text-[var(--text-muted)]" />
            <span>{t('paletteNewLocal')}</span>
          </button>
          <button
            onClick={() => {
              onClose();
              onOpenSiteManager();
            }}
            className="w-full px-3 py-2 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left text-[var(--text-secondary)]"
          >
            <Server className="w-4 h-4 text-[var(--text-muted)]" />
            <span>{t('paletteOpenSM')}</span>
          </button>
          {filtered.map((s) => (
            <button
              key={s.id}
              onClick={() => {
                onConnectSite(s);
                onClose();
              }}
              className="w-full px-3 py-2 flex items-center justify-between hover:bg-[var(--bg-hover)] text-left"
            >
              <div className="flex items-center gap-2 min-w-0">
                <Server className="w-4 h-4 text-[var(--text-muted)] shrink-0" />
                <span className="font-medium truncate">{s.name}</span>
              </div>
              <span className="font-mono text-[11px] text-[var(--text-muted)]">
                {s.username}@{s.host}:{s.port}
              </span>
            </button>
          ))}
        </div>
      </div>
    </div>
  );
};
