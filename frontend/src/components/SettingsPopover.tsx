import React, { useEffect, useRef, useState } from 'react';
import {
  Check,
  ChevronDown,
  FileCode2,
  Keyboard,
  Languages,
  Minus,
  Palette,
  Plus,
  RefreshCw,
  SlidersHorizontal,
  Type,
  X,
} from 'lucide-react';
import { api } from '../api/bridge';
import type { ConflictPolicy, EditorCandidate, ServerToServerPolicy, ThemeName, UpdateInfo } from '../types/models';
import { useI18n, type Locale } from '../i18n';

export const DEFAULT_FONT_SIZE = 12;
export const MIN_FONT_SIZE = 11;
export const MAX_FONT_SIZE = 18;
const MIB = 1024 * 1024;

interface SettingsPopoverProps {
  open: boolean;
  appVersion: string;
  onClose: () => void;
  anchorRef: React.RefObject<HTMLButtonElement | null>;
  theme: ThemeName;
  onChangeTheme: (theme: ThemeName) => void;
  locale: Locale;
  onChangeLocale: (locale: Locale) => void;
  conflictPolicy: ConflictPolicy;
  onChangeConflictPolicy: (policy: ConflictPolicy) => void;
  preferSnapshotDownload: boolean;
  onChangePreferSnapshotDownload: (enabled: boolean) => void;
  serverToServer: ServerToServerPolicy;
  onChangeServerToServer: (policy: ServerToServerPolicy) => void;
  fontSize: number;
  onChangeFontSize: (size: number) => void;
  editorCmd: string;
  onChangeEditorCmd: (cmd: string) => void;
  noExtEditorCmd: string;
  onClearNoExtEditorCmd: () => void;
  detectedEditors: EditorCandidate[];
  vimMode: boolean;
  onToggleVimMode: () => void;
}

const THEME_OPTIONS: {
  id: ThemeName;
  labelKey: 'themeDark' | 'themeLight' | 'themeCatppuccin' | 'themeNord';
  bg: string;
  accent: string;
}[] = [
  { id: 'dark', labelKey: 'themeDark', bg: '#0d1117', accent: '#3b82f6' },
  { id: 'light', labelKey: 'themeLight', bg: '#ffffff', accent: '#2563eb' },
  { id: 'catppuccin', labelKey: 'themeCatppuccin', bg: '#1e1e2e', accent: '#89b4fa' },
  { id: 'nord', labelKey: 'themeNord', bg: '#2e3440', accent: '#88c0d0' },
];

export const SettingsPopover: React.FC<SettingsPopoverProps> = ({
  open,
  appVersion,
  onClose,
  anchorRef,
  theme,
  onChangeTheme,
  locale,
  onChangeLocale,
  conflictPolicy,
  onChangeConflictPolicy,
  preferSnapshotDownload,
  onChangePreferSnapshotDownload,
  serverToServer,
  onChangeServerToServer,
  fontSize,
  onChangeFontSize,
  editorCmd,
  onChangeEditorCmd,
  noExtEditorCmd,
  onClearNoExtEditorCmd,
  detectedEditors,
  vimMode,
  onToggleVimMode,
}) => {
  const { t } = useI18n();
  const panelRef = useRef<HTMLDivElement>(null);
  const [update, setUpdate] = useState<UpdateInfo>();
  const [updateAction, setUpdateAction] = useState<'checking' | 'installing'>();
  const [updateError, setUpdateError] = useState('');
  const [installedVersion, setInstalledVersion] = useState('');

  async function checkForUpdate() {
    setUpdateAction('checking');
    setUpdate(undefined);
    setUpdateError('');
    try {
      setUpdate(await api.checkForUpdate());
    } catch (err) {
      setUpdateError(t('updateCheckFailed', { err: String(err) }));
    } finally {
      setUpdateAction(undefined);
    }
  }

  async function installUpdate(version: string) {
    setUpdateAction('installing');
    setUpdateError('');
    try {
      await api.installUpdate(version);
      setInstalledVersion(version);
    } catch (err) {
      setUpdateError(t('updateInstallFailed', { err: String(err) }));
    } finally {
      setUpdateAction(undefined);
    }
  }

  async function openUpdateReleases() {
    try {
      await api.openUpdateReleases();
    } catch (err) {
      setUpdateError(String(err));
    }
  }

  useEffect(() => {
    if (!open) return;
    const onMouseDown = (e: MouseEvent) => {
      const target = e.target as Node;
      if (panelRef.current?.contains(target) || anchorRef.current?.contains(target)) {
        return;
      }
      onClose();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        onClose();
      }
    };
    document.addEventListener('mousedown', onMouseDown);
    window.addEventListener('keydown', onKeyDown, true);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      window.removeEventListener('keydown', onKeyDown, true);
    };
  }, [open, onClose, anchorRef]);

  if (!open) return null;

  const trimmedEditor = editorCmd.trim();

  return (
    <div
      ref={panelRef}
      role="dialog"
      aria-label={t('settingsTitle')}
      className="fixed right-2.5 top-11 z-50 w-80 max-h-[calc(100vh-56px)] overflow-y-auto rounded-lg bg-[var(--bg-surface)] border border-[var(--border-strong)] shadow-2xl text-xs text-[var(--text-primary)]"
    >
      <div className="px-3.5 py-2.5 border-b border-[var(--border-subtle)] flex items-center justify-between sticky top-0 bg-[var(--bg-surface)] z-10">
        <span className="font-semibold text-[12px] tracking-tight">{t('settingsTitle')}</span>
        {appVersion && <span className="text-[10px] font-mono text-[var(--text-muted)]">v{appVersion}</span>}
      </div>

      <div className="p-3.5 space-y-3.5">
        <section aria-label={t('updateTitle')} className="space-y-1.5 border-b border-[var(--border-subtle)] pb-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[11px] font-medium text-[var(--text-muted)]">{t('updateTitle')}</span>
            <button
              type="button"
              disabled={!!updateAction || !!installedVersion}
              onClick={checkForUpdate}
              className="flex items-center gap-1.5 rounded-md border border-[var(--border-strong)] px-2 py-1 hover:bg-[var(--bg-hover)] disabled:opacity-50"
            >
              <RefreshCw className={`h-3 w-3 ${updateAction === 'checking' ? 'animate-spin' : ''}`} />
              {t(updateAction === 'checking' ? 'updateChecking' : 'updateCheck')}
            </button>
          </div>
          <div aria-live="polite" className="space-y-1 text-[11px] text-[var(--text-secondary)]">
            {installedVersion && <p>{t('updateInstalled', { version: installedVersion })}</p>}
            {update && !installedVersion && (
              <p>{t(update.available ? 'updateAvailable' : 'updateCurrent', { version: update.latestVersion })}</p>
            )}
            {updateError && <p className="break-words text-red-600 dark:text-red-400">{updateError}</p>}
          </div>
          {update?.available && !installedVersion && (
            <>
              {update.installPath && (
                <p className="break-all text-[10px] text-[var(--text-muted)]">
                  {t('updateTarget', { path: update.installPath })}
                </p>
              )}
              <div className="flex flex-wrap items-center gap-2">
                {update.installPath && (
                  <button
                    type="button"
                    disabled={!!updateAction}
                    onClick={() => installUpdate(update.latestVersion)}
                    className="rounded-md bg-blue-600 px-2 py-1 text-white hover:bg-blue-700 disabled:opacity-60"
                  >
                    {t(updateAction === 'installing' ? 'updateInstalling' : 'updateInstall')}
                  </button>
                )}
                <button type="button" onClick={openUpdateReleases} className="text-blue-600 hover:underline dark:text-blue-400">
                  {t('updateReleasePage')}
                </button>
              </div>
            </>
          )}
        </section>

        <label className="flex items-start justify-between gap-3">
          <span className="min-w-0">
            <span className="block text-[11px] font-medium text-[var(--text-primary)]">{t('settingsSnapshotDownload')}</span>
            <span className="mt-0.5 block text-[10px] text-[var(--text-muted)]">{t('settingsSnapshotDownloadDesc')}</span>
          </span>
          <input
            type="checkbox"
            role="switch"
            aria-label={t('settingsSnapshotDownload')}
            checked={preferSnapshotDownload}
            onChange={(event) => onChangePreferSnapshotDownload(event.target.checked)}
            className="mt-0.5 h-4 w-4 shrink-0 cursor-pointer accent-blue-600"
          />
        </label>

        <div className="space-y-1.5 border-b border-[var(--border-subtle)] pb-3">
          <label className="flex items-center justify-between gap-3 text-[11px] font-medium">
            <span>{t('settingsServerToServer')}</span>
            <input
              type="checkbox"
              role="switch"
              checked={!serverToServer.disabled}
              onChange={(event) => onChangeServerToServer({ ...serverToServer, disabled: !event.target.checked })}
              className="h-4 w-4 shrink-0 cursor-pointer accent-blue-600"
            />
          </label>
          <label className="flex items-center justify-between gap-3 text-[11px] text-[var(--text-secondary)]">
            <span>{t('settingsServerToServerMin')}</span>
            <input
              type="number"
              min={0}
              max={Math.floor(Number.MAX_SAFE_INTEGER / MIB)}
              step={1}
              disabled={serverToServer.disabled}
              value={serverToServer.minBytes / MIB}
              onChange={(event) => {
                const mib = Number(event.target.value);
                if (Number.isSafeInteger(mib) && mib >= 0 && Number.isSafeInteger(mib * MIB)) {
                  onChangeServerToServer({ ...serverToServer, minBytes: mib * MIB });
                }
              }}
              className="h-7 w-24 rounded-md border border-[var(--border-strong)] bg-[var(--bg-input)] px-2 font-mono disabled:opacity-50"
            />
          </label>
          <p className="text-[10px] text-[var(--text-muted)]">{t('settingsServerToServerDesc')}</p>
        </div>

        {/* Theme picker */}
        <div className="space-y-1.5">
          <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)]">
            <Palette className="w-3.5 h-3.5" />
            <span>{t('settingsAppearance')}</span>
          </div>
          <div className="grid grid-cols-2 gap-1.5">
            {THEME_OPTIONS.map((opt) => {
              const selected = theme === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  onClick={() => onChangeTheme(opt.id)}
                  className={`flex items-center justify-between px-2 py-1.5 rounded-md border text-left transition-colors ${
                    selected
                      ? 'border-blue-500 bg-blue-500/10 text-[var(--text-primary)] font-medium'
                      : 'border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:bg-[var(--bg-hover)]'
                  }`}
                >
                  <span className="flex items-center gap-1.5 min-w-0">
                    <span
                      className="w-3.5 h-3.5 rounded-full border border-black/20 dark:border-white/20 shrink-0 relative overflow-hidden"
                      style={{ backgroundColor: opt.bg }}
                    >
                      <span
                        className="absolute right-0 top-0 bottom-0 w-1.5"
                        style={{ backgroundColor: opt.accent }}
                      />
                    </span>
                    <span className="truncate text-[11px]">{t(opt.labelKey)}</span>
                  </span>
                  {selected && <Check className="w-3 h-3 text-blue-500 shrink-0" />}
                </button>
              );
            })}
          </div>
        </div>

        {/* Font Size */}
        <div className="space-y-1.5">
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)]">
              <Type className="w-3.5 h-3.5" />
              <span>{t('settingsFontSize')}</span>
            </div>
            {fontSize !== DEFAULT_FONT_SIZE && (
              <button
                type="button"
                onClick={() => onChangeFontSize(DEFAULT_FONT_SIZE)}
                className="text-[10px] text-blue-500 hover:underline"
              >
                {t('settingsFontReset')}
              </button>
            )}
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              disabled={fontSize <= MIN_FONT_SIZE}
              onClick={() => onChangeFontSize(Math.max(MIN_FONT_SIZE, fontSize - 1))}
              className="h-7 w-7 flex items-center justify-center rounded-md border border-[var(--border-strong)] bg-[var(--bg-input)] hover:bg-[var(--bg-hover)] disabled:opacity-35 transition-colors"
            >
              <Minus className="w-3.5 h-3.5" />
            </button>
            <input
              type="range"
              min={MIN_FONT_SIZE}
              max={MAX_FONT_SIZE}
              step={1}
              value={fontSize}
              onChange={(e) => onChangeFontSize(Number(e.target.value))}
              className="flex-1 accent-blue-500 cursor-pointer"
            />
            <button
              type="button"
              disabled={fontSize >= MAX_FONT_SIZE}
              onClick={() => onChangeFontSize(Math.min(MAX_FONT_SIZE, fontSize + 1))}
              className="h-7 w-7 flex items-center justify-center rounded-md border border-[var(--border-strong)] bg-[var(--bg-input)] hover:bg-[var(--bg-hover)] disabled:opacity-35 transition-colors"
            >
              <Plus className="w-3.5 h-3.5" />
            </button>
            <span className="w-10 text-right font-mono text-[11px] text-[var(--text-primary)]">{fontSize}px</span>
          </div>
        </div>

        {/* Local Editor */}
        <div className="space-y-1.5">
          <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)]">
            <FileCode2 className="w-3.5 h-3.5" />
            <span>{t('settingsEditor')}</span>
          </div>
          <div className="relative">
            <input
              value={editorCmd}
              onChange={(e) => onChangeEditorCmd(e.target.value)}
              placeholder={t('settingsEditorPh')}
              className="w-full h-7 pl-2 pr-6 rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] font-mono text-[11px] focus:outline-none focus:border-blue-500"
            />
            {editorCmd && (
              <button
                type="button"
                onClick={() => onChangeEditorCmd('')}
                className="absolute right-1.5 top-1/2 -translate-y-1/2 text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              >
                <X className="w-3 h-3" />
              </button>
            )}
          </div>
          <div className="flex flex-wrap gap-1">
            <button
              type="button"
              onClick={() => onChangeEditorCmd('')}
              className={`px-2 py-0.5 rounded text-[10px] border transition-colors ${
                trimmedEditor === ''
                  ? 'border-blue-500 bg-blue-500/15 text-blue-600 dark:text-blue-300 font-medium'
                  : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
              }`}
            >
              {t('settingsEditorSystem')}
            </button>
            {detectedEditors
              .filter((ed) => ed.category !== 'app')
              .map((ed) => {
                const active = trimmedEditor === ed.command;
                return (
                  <button
                    key={ed.command}
                    type="button"
                    onClick={() => onChangeEditorCmd(ed.command)}
                    className={`px-2 py-0.5 rounded text-[10px] border transition-colors ${
                      active
                        ? 'border-blue-500 bg-blue-500/15 text-blue-600 dark:text-blue-300 font-medium'
                        : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
                    }`}
                    title={ed.command}
                  >
                    {ed.name}
                  </button>
                );
              })}
          </div>
          <p className="text-[10px] leading-relaxed text-[var(--text-muted)]">{t('settingsEditorHint')}</p>
          {noExtEditorCmd && (
            <div className="flex items-center justify-between gap-2 pt-1 text-[10px] text-[var(--text-muted)]">
              <span className="truncate">
                {t('settingsNoExtLabel')}:{' '}
                <code className="font-mono text-[var(--text-secondary)]">{noExtEditorCmd}</code>
              </span>
              <button
                type="button"
                onClick={onClearNoExtEditorCmd}
                className="text-blue-500 hover:underline shrink-0"
              >
                {t('settingsNoExtReset')}
              </button>
            </div>
          )}
        </div>

        {/* Language */}
        <div className="space-y-1.5">
          <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)]">
            <Languages className="w-3.5 h-3.5" />
            <span>{t('settingsLanguage')}</span>
          </div>
          <div className="grid grid-cols-2 gap-1 p-0.5 rounded-md bg-[var(--bg-canvas)] border border-[var(--border-subtle)]">
            {(
              [
                ['zh', '简体中文'],
                ['en', 'English'],
              ] as const
            ).map(([code, label]) => (
              <button
                key={code}
                type="button"
                onClick={() => onChangeLocale(code)}
                className={`py-1 rounded text-[11px] transition-colors ${
                  locale === code
                    ? 'bg-[var(--bg-surface)] text-[var(--text-primary)] font-medium shadow-xs border border-[var(--border-subtle)]'
                    : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                }`}
              >
                {label}
              </button>
            ))}
          </div>
        </div>

        {/* Conflict Policy */}
        <div className="space-y-1.5">
          <label className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)]">
            <SlidersHorizontal className="w-3.5 h-3.5" />
            <span>{t('settingsConflict')}</span>
          </label>
          <div className="relative">
            <select
              value={conflictPolicy}
              onChange={(e) => onChangeConflictPolicy(e.target.value as ConflictPolicy)}
              className="w-full h-7 pl-2 pr-7 appearance-none rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] text-[11px] cursor-pointer focus:outline-none focus:border-blue-500"
            >
              <option value="resume">{t('conflictResume')}</option>
              <option value="overwrite">{t('conflictOverwrite')}</option>
              <option value="skip">{t('conflictSkip')}</option>
              <option value="rename">{t('conflictRename')}</option>
            </select>
            <ChevronDown className="w-3.5 h-3.5 text-[var(--text-muted)] absolute right-2 top-1/2 -translate-y-1/2 pointer-events-none" />
          </div>
        </div>

        {/* Vim Mode Toggle */}
        <div className="pt-2 border-t border-[var(--border-subtle)] flex items-center justify-between gap-2">
          <div className="min-w-0">
            <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-primary)]">
              <Keyboard className="w-3.5 h-3.5 text-[var(--text-muted)]" />
              <span>{t('settingsVim')}</span>
            </div>
            <p className="text-[10px] text-[var(--text-muted)] mt-0.5 truncate">{t('settingsVimDesc')}</p>
          </div>
          <button
            type="button"
            role="switch"
            aria-checked={vimMode}
            onClick={onToggleVimMode}
            className={`relative inline-flex h-5 w-9 shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors ${
              vimMode ? 'bg-blue-600' : 'bg-[var(--bg-elevated)]'
            }`}
          >
            <span
              className={`pointer-events-none inline-block h-4 w-4 rounded-full bg-white shadow transition-transform ${
                vimMode ? 'translate-x-4' : 'translate-x-0'
              }`}
            />
          </button>
        </div>
      </div>
    </div>
  );
};
