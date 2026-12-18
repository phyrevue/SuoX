import React, { useRef, useState } from 'react';
import { MOTION_EXIT_MS, PresenceFrame, usePresenceState } from '../utils/motion';
import {
  ArrowLeftRight,
  Camera,
  Check,
  CheckCircle2,
  ChevronDown,
  Download,
  ExternalLink,
  FileCode2,
  Keyboard,
  Languages,
  Minus,
  Palette,
  Plus,
  RefreshCw,
  SlidersHorizontal,
  Sparkles,
  Type,
  X,
  Zap,
  Wind,
} from 'lucide-react';
import { api } from '../api/bridge';
import type {
  ConflictPolicy,
  EditorCandidate,
  ServerToServerPolicy,
  ThemeName,
  UpdateInfo,
} from '../types/models';
import { LOCALE_OPTIONS, useI18n, type Locale } from '../i18n';
import { BrandLogo } from './BrandLogo';
import { useModalA11y } from '../utils/useModalA11y';

export const DEFAULT_FONT_SIZE = 12;
export const MIN_FONT_SIZE = 11;
export const MAX_FONT_SIZE = 18;
const MIB = 1024 * 1024;
const S2S_PRESETS_MIB = [0, 10, 50, 100] as const;
const S2S_CONCURRENT_PRESETS = [1, 2, 4, 6, 8] as const;

type SettingsTab = 'appearance' | 'transfer' | 'editor' | 'about';

interface SettingsPopoverProps {
  open: boolean;
  appVersion: string;
  onClose: () => void;
  anchorRef: React.RefObject<HTMLButtonElement | null>;
  theme: ThemeName;
  onChangeTheme: (theme: ThemeName) => void;
  reduceMotion: boolean;
  onChangeReduceMotion: (enabled: boolean) => void;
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
  canvas: string;
  surface: string;
  border: string;
  accent: string;
  text: string;
}[] = [
  {
    id: 'dark',
    labelKey: 'themeDark',
    canvas: '#0d1117',
    surface: '#161b22',
    border: '#30363d',
    accent: '#3b82f6',
    text: '#c9d1d9',
  },
  {
    id: 'light',
    labelKey: 'themeLight',
    canvas: '#ffffff',
    surface: '#f6f8fa',
    border: '#d0d7de',
    accent: '#2563eb',
    text: '#374151',
  },
  {
    id: 'catppuccin',
    labelKey: 'themeCatppuccin',
    canvas: '#1e1e2e',
    surface: '#181825',
    border: '#45475a',
    accent: '#89b4fa',
    text: '#cdd6f4',
  },
  {
    id: 'nord',
    labelKey: 'themeNord',
    canvas: '#2e3440',
    surface: '#242933',
    border: '#4c566a',
    accent: '#88c0d0',
    text: '#eceff4',
  },
];

const CONFLICT_OPTIONS: ReadonlyArray<{
  id: ConflictPolicy;
  labelKey: 'conflictResume' | 'conflictOverwrite' | 'conflictSkip' | 'conflictRename';
}> = [
  { id: 'resume', labelKey: 'conflictResume' },
  { id: 'overwrite', labelKey: 'conflictOverwrite' },
  { id: 'skip', labelKey: 'conflictSkip' },
  { id: 'rename', labelKey: 'conflictRename' },
];

const ToggleSwitch: React.FC<{
  checked: boolean;
  onChange: (checked: boolean) => void;
  ariaLabel: string;
}> = ({ checked, onChange, ariaLabel }) => (
  <button
    type="button"
    role="switch"
    aria-checked={checked}
    aria-label={ariaLabel}
    onClick={() => onChange(!checked)}
    className={`relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border-2 border-transparent transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-blue-500/60 ${
      checked ? 'bg-blue-600' : 'bg-[var(--border-strong)]'
    }`}
  >
    <span
      className={`pointer-events-none inline-block h-4 w-4 rounded-full bg-white shadow-sm transition-transform ${
        checked ? 'translate-x-4' : 'translate-x-0'
      }`}
    />
  </button>
);

const ModalKeyTrap: React.FC<{
  dialogRef: React.RefObject<HTMLDivElement | null>;
  onClose: () => void;
}> = ({ dialogRef, onClose }) => {
  useModalA11y(dialogRef, onClose);
  return null;
};

export const SettingsPopover: React.FC<SettingsPopoverProps> = ({
  open,
  appVersion,
  onClose,
  theme,
  onChangeTheme,
  reduceMotion,
  onChangeReduceMotion,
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
  const dialogRef = useRef<HTMLDivElement>(null);
  const [activeTab, setActiveTab] = useState<SettingsTab>('appearance');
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

  // Stays mounted (and keeps its state) while open is false; the exit
  // animation plays before the panel is removed.
  const presence = usePresenceState(open, MOTION_EXIT_MS.dialog);
  if (!presence.mounted) return null;

  const trimmedEditor = editorCmd.trim();
  const s2sMinMiB = Math.round(serverToServer.minBytes / MIB);
  const s2sMaxConcurrent = serverToServer.maxConcurrent ?? 4;

  const navItems: {
    id: SettingsTab;
    label: string;
    icon: React.ReactNode;
    badge?: boolean;
  }[] = [
    { id: 'appearance', label: t('settingsTabAppearance'), icon: <Palette className="w-3.5 h-3.5 shrink-0" /> },
    { id: 'transfer', label: t('settingsTabTransfer'), icon: <ArrowLeftRight className="w-3.5 h-3.5 shrink-0" /> },
    { id: 'editor', label: t('settingsTabEditor'), icon: <FileCode2 className="w-3.5 h-3.5 shrink-0" /> },
    {
      id: 'about',
      label: t('settingsTabAbout'),
      icon: <Sparkles className="w-3.5 h-3.5 shrink-0" />,
      badge: !!update?.available && !installedVersion,
    },
  ];

  const activeNav = navItems.find((n) => n.id === activeTab) ?? navItems[0];

  return (
    <PresenceFrame variant="dialog" exiting={presence.exiting}>
      <div
        className="fixed inset-0 z-50 flex items-center justify-center p-4"
        style={{ backgroundColor: 'var(--bg-overlay)' }}
        onClick={onClose}
      >
        <div
          ref={dialogRef}
          role="dialog"
          aria-modal="true"
          aria-label={t('settingsTitle')}
          onClick={(e) => e.stopPropagation()}
          className="w-[700px] max-w-[calc(100vw-32px)] h-[540px] max-h-[calc(100vh-48px)] flex rounded-xl bg-[var(--bg-canvas)] border border-[var(--border-strong)] shadow-2xl overflow-hidden text-[var(--text-primary)]"
        >
          <ModalKeyTrap dialogRef={dialogRef} onClose={onClose} />
          {/* Left Navigation Sidebar */}
          <aside className="w-44 shrink-0 bg-[var(--bg-surface)] border-r border-[var(--border-subtle)] flex flex-col">
            <div className="px-4 py-3.5 border-b border-[var(--border-subtle)]">
              <div className="font-semibold text-[13px] tracking-tight text-[var(--text-primary)]">
                {t('settingsTitle')}
              </div>
              {appVersion && (
                <div className="mt-0.5 text-[10px] font-mono text-[var(--text-muted)]">
                  {t('appName')} · v{appVersion}
                </div>
              )}
            </div>

            <nav className="p-2 space-y-0.5 flex-1">
              {navItems.map((item) => {
                const active = activeTab === item.id;
                return (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => setActiveTab(item.id)}
                    className={`w-full flex items-center gap-2 px-2.5 py-2 rounded-lg text-[12px] text-left transition-colors ${
                      active
                        ? 'bg-blue-500/12 text-blue-600 dark:text-blue-400 font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                    }`}
                  >
                    {item.icon}
                    <span className="truncate flex-1">{item.label}</span>
                    {item.badge && (
                      <span className="w-2 h-2 rounded-full bg-blue-500 shrink-0" />
                    )}
                  </button>
                );
              })}
            </nav>
          </aside>

          {/* Right Content Pane */}
          <div className="flex-1 min-w-0 flex flex-col bg-[var(--bg-canvas)]">
            <div className="h-12 px-5 border-b border-[var(--border-subtle)] flex items-center justify-between shrink-0">
              <div className="flex items-center gap-2 text-[13px] font-semibold text-[var(--text-primary)]">
                <span className="text-[var(--text-muted)]">{activeNav.icon}</span>
                <span>{activeNav.label}</span>
              </div>
              <button
                type="button"
                onClick={onClose}
                className="p-1.5 rounded-lg text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors"
                aria-label={t('syncClose')}
              >
                <X className="w-4 h-4" />
              </button>
            </div>

            <div className="flex-1 overflow-y-auto p-5 space-y-5">
              {activeTab === 'appearance' && (
                <>
                  {/* Theme Cards with Mini Dual-Pane Preview */}
                  <section className="space-y-2.5">
                    <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
                      <Palette className="w-3.5 h-3.5" />
                      <span>{t('settingsAppearance')}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2.5">
                      {THEME_OPTIONS.map((opt) => {
                        const selected = theme === opt.id;
                        return (
                          <button
                            key={opt.id}
                            type="button"
                            onClick={() => onChangeTheme(opt.id)}
                            className={`group relative flex flex-col rounded-xl border p-2.5 text-left transition-all ${
                              selected
                                ? 'border-blue-500 bg-blue-500/8 ring-1 ring-blue-500/30'
                                : 'border-[var(--border-subtle)] bg-[var(--bg-surface)]/70 hover:border-[var(--border-strong)] hover:bg-[var(--bg-surface)]'
                            }`}
                          >
                            {/* Mini dual-pane window preview */}
                            <div
                              className="w-full h-12 rounded-md border overflow-hidden flex flex-col mb-2"
                              style={{ backgroundColor: opt.canvas, borderColor: opt.border }}
                            >
                              <div
                                className="h-2.5 px-1.5 flex items-center gap-1 border-b"
                                style={{ backgroundColor: opt.surface, borderColor: opt.border }}
                              >
                                <span className="w-1.5 h-1.5 rounded-full" style={{ backgroundColor: opt.accent }} />
                                <span className="w-5 h-1 rounded-full opacity-40" style={{ backgroundColor: opt.text }} />
                              </div>
                              <div className="flex-1 flex">
                                <div className="flex-1 p-1 space-y-1 border-r" style={{ borderColor: opt.border }}>
                                  <div className="h-1.5 w-3/4 rounded-sm opacity-30" style={{ backgroundColor: opt.text }} />
                                  <div className="h-1.5 w-full rounded-sm opacity-25" style={{ backgroundColor: opt.accent }} />
                                  <div className="h-1.5 w-2/3 rounded-sm opacity-20" style={{ backgroundColor: opt.text }} />
                                </div>
                                <div className="flex-1 p-1 space-y-1">
                                  <div className="h-1.5 w-2/3 rounded-sm opacity-25" style={{ backgroundColor: opt.text }} />
                                  <div className="h-1.5 w-5/6 rounded-sm opacity-20" style={{ backgroundColor: opt.text }} />
                                  <div className="h-1.5 w-1/2 rounded-sm opacity-20" style={{ backgroundColor: opt.text }} />
                                </div>
                              </div>
                            </div>
                            <div className="flex items-center justify-between">
                              <span className="text-[12px] font-medium text-[var(--text-primary)]">
                                {t(opt.labelKey)}
                              </span>
                              {selected && (
                                <span className="w-4 h-4 rounded-full bg-blue-600 text-white flex items-center justify-center">
                                  <Check className="w-2.5 h-2.5 stroke-[3]" />
                                </span>
                              )}
                            </div>
                          </button>
                        );
                      })}
                    </div>
                  </section>

                  {/* Language Dropdown */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-3.5">
                    <div className="flex items-center justify-between gap-3">
                      <label
                        htmlFor="suox-settings-language"
                        className="flex items-center gap-1.5 text-[12px] font-medium text-[var(--text-primary)]"
                      >
                        <Languages className="w-3.5 h-3.5 text-[var(--text-muted)]" />
                        <span>{t('settingsLanguage')}</span>
                      </label>
                      <div className="relative w-56">
                        <select
                          id="suox-settings-language"
                          value={locale}
                          onChange={(e) => onChangeLocale(e.target.value as Locale)}
                          aria-label={t('settingsLanguage')}
                          className="w-full h-8 pl-3 pr-8 rounded-lg bg-[var(--bg-input)] border border-[var(--border-strong)] text-[12px] text-[var(--text-primary)] appearance-none cursor-pointer focus:outline-none focus:border-blue-500 transition-colors"
                        >
                          {LOCALE_OPTIONS.map(({ code, label, htmlLang }) => (
                            <option key={code} value={code}>
                              {label} ({htmlLang})
                            </option>
                          ))}
                        </select>
                        <ChevronDown className="w-3.5 h-3.5 text-[var(--text-muted)] absolute right-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                      </div>
                    </div>
                  </section>

                  {/* Font Size Card with Live Preview */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-3.5 space-y-3">
                    <div className="flex items-center justify-between">
                      <div className="flex items-center gap-1.5 text-[12px] font-medium text-[var(--text-primary)]">
                        <Type className="w-3.5 h-3.5 text-[var(--text-muted)]" />
                        <span>{t('settingsFontSize')}</span>
                      </div>
                      <div className="flex items-center gap-2">
                        {fontSize !== DEFAULT_FONT_SIZE && (
                          <button
                            type="button"
                            onClick={() => onChangeFontSize(DEFAULT_FONT_SIZE)}
                            className="text-[11px] text-blue-600 dark:text-blue-400 hover:underline"
                          >
                            {t('settingsFontReset')}
                          </button>
                        )}
                        <span className="px-2 py-0.5 rounded-md bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono text-[11px] text-[var(--text-primary)]">
                          {fontSize}px
                        </span>
                      </div>
                    </div>
                    <div className="flex items-center gap-2">
                      <button
                        type="button"
                        disabled={fontSize <= MIN_FONT_SIZE}
                        onClick={() => onChangeFontSize(Math.max(MIN_FONT_SIZE, fontSize - 1))}
                        className="h-7 w-7 flex items-center justify-center rounded-lg border border-[var(--border-strong)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] disabled:opacity-35 transition-colors"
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
                        className="flex-1 accent-blue-600 cursor-pointer"
                      />
                      <button
                        type="button"
                        disabled={fontSize >= MAX_FONT_SIZE}
                        onClick={() => onChangeFontSize(Math.min(MAX_FONT_SIZE, fontSize + 1))}
                        className="h-7 w-7 flex items-center justify-center rounded-lg border border-[var(--border-strong)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] disabled:opacity-35 transition-colors"
                      >
                        <Plus className="w-3.5 h-3.5" />
                      </button>
                    </div>
                    <div
                      className="px-3 py-1.5 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] flex items-center justify-between text-[var(--text-secondary)] font-mono"
                      style={{ fontSize: `${fontSize}px` }}
                    >
                      <span className="truncate text-[var(--text-primary)]">vasp.out</span>
                      <span className="text-[var(--text-muted)] shrink-0 ml-3">5.9 KiB · 2026-12-08</span>
                    </div>
                  </section>

                  {/* Reduce Motion Card */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-3.5 flex items-start justify-between gap-4">
                    <div className="flex items-start gap-1.5 min-w-0">
                      <Wind className="w-3.5 h-3.5 mt-0.5 shrink-0 text-[var(--text-muted)]" />
                      <div className="min-w-0">
                        <div className="text-[12px] font-medium text-[var(--text-primary)]">{t('settingsReduceMotion')}</div>
                        <p className="mt-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
                          {t('settingsReduceMotionDesc')}
                        </p>
                      </div>
                    </div>
                    <div className="pt-0.5">
                      <ToggleSwitch
                        checked={reduceMotion}
                        onChange={onChangeReduceMotion}
                        ariaLabel={t('settingsReduceMotion')}
                      />
                    </div>
                  </section>
                </>
              )}

              {activeTab === 'transfer' && (
                <>
                  {/* Snapshot Download Card */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-4 flex items-start justify-between gap-4">
                    <div className="flex items-start gap-3 min-w-0">
                      <div className="w-8 h-8 rounded-lg bg-blue-500/12 text-blue-600 dark:text-blue-400 flex items-center justify-center shrink-0 mt-0.5">
                        <Camera className="w-4 h-4" />
                      </div>
                      <div className="min-w-0">
                        <div className="text-[12px] font-medium text-[var(--text-primary)]">
                          {t('settingsSnapshotDownload')}
                        </div>
                        <p className="mt-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
                          {t('settingsSnapshotDownloadDesc')}
                        </p>
                      </div>
                    </div>
                    <div className="pt-0.5">
                      <ToggleSwitch
                        checked={preferSnapshotDownload}
                        onChange={onChangePreferSnapshotDownload}
                        ariaLabel={t('settingsSnapshotDownload')}
                      />
                    </div>
                  </section>

                  {/* Direct S2S Card */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-4 space-y-3.5">
                    <div className="flex items-start justify-between gap-4">
                      <div className="flex items-start gap-3 min-w-0">
                        <div className="w-8 h-8 rounded-lg bg-amber-500/12 text-amber-600 dark:text-amber-400 flex items-center justify-center shrink-0 mt-0.5">
                          <Zap className="w-4 h-4" />
                        </div>
                        <div className="min-w-0">
                          <div className="text-[12px] font-medium text-[var(--text-primary)]">
                            {t('settingsServerToServer')}
                          </div>
                          <p className="mt-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
                            {t('settingsServerToServerDesc')}
                          </p>
                        </div>
                      </div>
                      <div className="pt-0.5">
                        <ToggleSwitch
                          checked={!serverToServer.disabled}
                          onChange={(enabled) =>
                            onChangeServerToServer({ ...serverToServer, disabled: !enabled })
                          }
                          ariaLabel={t('settingsServerToServer')}
                        />
                      </div>
                    </div>

                    <div
                      className={`pt-3 border-t border-[var(--border-subtle)] flex flex-wrap items-center justify-between gap-2 transition-opacity ${
                        serverToServer.disabled ? 'opacity-45 pointer-events-none' : ''
                      }`}
                    >
                      <span className="text-[11px] font-medium text-[var(--text-secondary)]">
                        {t('settingsServerToServerMin')}
                      </span>
                      <div className="flex items-center gap-1.5">
                        {S2S_PRESETS_MIB.map((preset) => {
                          const active = s2sMinMiB === preset;
                          return (
                            <button
                              key={preset}
                              type="button"
                              onClick={() =>
                                onChangeServerToServer({ ...serverToServer, minBytes: preset * MIB })
                              }
                              className={`h-7 px-2 rounded-md text-[11px] border transition-colors ${
                                active
                                  ? 'border-blue-500 bg-blue-500/12 text-blue-600 dark:text-blue-400 font-medium'
                                  : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
                              }`}
                            >
                              {preset === 0 ? t('settingsUnlimited') : `${preset}`}
                            </button>
                          );
                        })}
                        <div className="relative">
                          <input
                            type="number"
                            min={0}
                            max={Math.floor(Number.MAX_SAFE_INTEGER / MIB)}
                            step={1}
                            disabled={serverToServer.disabled}
                            value={s2sMinMiB}
                            onChange={(event) => {
                              const mib = Number(event.target.value);
                              if (Number.isSafeInteger(mib) && mib >= 0 && Number.isSafeInteger(mib * MIB)) {
                                onChangeServerToServer({ ...serverToServer, minBytes: mib * MIB });
                              }
                            }}
                            className="h-7 w-24 rounded-md border border-[var(--border-strong)] bg-[var(--bg-input)] pl-2.5 pr-9 font-mono text-[11px] text-[var(--text-primary)] focus:outline-none focus:border-blue-500"
                          />
                          <span className="pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 text-[10px] font-mono text-[var(--text-muted)]">
                            MiB
                          </span>
                        </div>
                      </div>
                    </div>

                    <div
                      className={`pt-3 border-t border-[var(--border-subtle)] space-y-2 transition-opacity ${
                        serverToServer.disabled ? 'opacity-45 pointer-events-none' : ''
                      }`}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="text-[11px] font-medium text-[var(--text-secondary)]">
                          {t('settingsServerToServerMaxConcurrent')}
                        </span>
                        <div className="flex items-center gap-1.5">
                          {S2S_CONCURRENT_PRESETS.map((preset) => {
                            const active = s2sMaxConcurrent === preset;
                            return (
                              <button
                                key={preset}
                                type="button"
                                onClick={() =>
                                  onChangeServerToServer({ ...serverToServer, maxConcurrent: preset })
                                }
                                className={`h-7 min-w-8 px-2 rounded-md text-[11px] font-mono border transition-colors ${
                                  active
                                    ? 'border-blue-500 bg-blue-500/12 text-blue-600 dark:text-blue-400 font-medium'
                                    : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
                                }`}
                              >
                                {preset}
                              </button>
                            );
                          })}
                        </div>
                      </div>
                      <p className="text-[11px] leading-relaxed text-[var(--text-muted)]">
                        {t('settingsServerToServerMaxConcurrentDesc')}
                      </p>
                    </div>
                  </section>

                  {/* Conflict Policy 2x2 Cards */}
                  <section className="space-y-2.5">
                    <div className="flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
                      <SlidersHorizontal className="w-3.5 h-3.5" />
                      <span>{t('settingsConflict')}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      {CONFLICT_OPTIONS.map((opt) => {
                        const selected = conflictPolicy === opt.id;
                        return (
                          <button
                            key={opt.id}
                            type="button"
                            onClick={() => onChangeConflictPolicy(opt.id)}
                            className={`flex items-center justify-between gap-2 px-3 py-2.5 rounded-xl border text-left transition-all ${
                              selected
                                ? 'border-blue-500 bg-blue-500/10 text-[var(--text-primary)] font-medium ring-1 ring-blue-500/25'
                                : 'border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:bg-[var(--bg-surface)]'
                            }`}
                          >
                            <span className="text-[11px] leading-snug">{t(opt.labelKey)}</span>
                            {selected && <Check className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400 shrink-0" />}
                          </button>
                        );
                      })}
                    </div>
                  </section>
                </>
              )}

              {activeTab === 'editor' && (
                <>
                  {/* Local Editor Card */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-4 space-y-3">
                    <div className="flex items-center gap-2 text-[12px] font-medium text-[var(--text-primary)]">
                      <FileCode2 className="w-4 h-4 text-purple-500" />
                      <span>{t('settingsEditor')}</span>
                    </div>
                    <div className="relative">
                      <input
                        value={editorCmd}
                        onChange={(e) => onChangeEditorCmd(e.target.value)}
                        placeholder={t('settingsEditorPh')}
                        className="w-full h-8 pl-3 pr-8 rounded-lg bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] font-mono text-[11px] focus:outline-none focus:border-blue-500"
                      />
                      {editorCmd && (
                        <button
                          type="button"
                          onClick={() => onChangeEditorCmd('')}
                          className="absolute right-2 top-1/2 -translate-y-1/2 p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                        >
                          <X className="w-3.5 h-3.5" />
                        </button>
                      )}
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      <button
                        type="button"
                        onClick={() => onChangeEditorCmd('')}
                        className={`px-2.5 py-1 rounded-md text-[11px] border transition-colors ${
                          trimmedEditor === ''
                            ? 'border-blue-500 bg-blue-500/12 text-blue-600 dark:text-blue-300 font-medium'
                            : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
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
                              className={`px-2.5 py-1 rounded-md text-[11px] border transition-colors ${
                                active
                                  ? 'border-blue-500 bg-blue-500/12 text-blue-600 dark:text-blue-300 font-medium'
                                  : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:border-[var(--border-strong)]'
                              }`}
                              title={ed.command}
                            >
                              {ed.name}
                            </button>
                          );
                        })}
                    </div>
                    <p className="text-[11px] leading-relaxed text-[var(--text-muted)]">
                      {t('settingsEditorHint')}
                    </p>
                    {noExtEditorCmd && (
                      <div className="pt-2.5 border-t border-[var(--border-subtle)] flex items-center justify-between gap-2 text-[11px]">
                        <span className="text-[var(--text-muted)] truncate">
                          {t('settingsNoExtLabel')}:{' '}
                          <code className="px-1.5 py-0.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono text-[var(--text-primary)]">
                            {noExtEditorCmd}
                          </code>
                        </span>
                        <button
                          type="button"
                          onClick={onClearNoExtEditorCmd}
                          className="text-blue-600 dark:text-blue-400 hover:underline shrink-0"
                        >
                          {t('settingsNoExtReset')}
                        </button>
                      </div>
                    )}
                  </section>

                  {/* Vim Mode Card */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-4 flex items-center justify-between gap-4">
                    <div className="flex items-start gap-3 min-w-0">
                      <div className="w-8 h-8 rounded-lg bg-emerald-500/12 text-emerald-600 dark:text-emerald-400 flex items-center justify-center shrink-0 mt-0.5">
                        <Keyboard className="w-4 h-4" />
                      </div>
                      <div className="min-w-0">
                        <div className="text-[12px] font-medium text-[var(--text-primary)]">
                          {t('settingsVim')}
                        </div>
                        <p className="mt-1 text-[11px] text-[var(--text-muted)]">
                          {t('settingsVimDesc')}
                        </p>
                        <div className="mt-2 flex items-center gap-1">
                          {['j', 'k', 'h', 'l', 'G'].map((k) => (
                            <kbd
                              key={k}
                              className="px-1.5 py-0.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-strong)] font-mono text-[10px] text-[var(--text-secondary)]"
                            >
                              {k}
                            </kbd>
                          ))}
                        </div>
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={vimMode}
                      onChange={() => onToggleVimMode()}
                      ariaLabel={t('settingsVim')}
                    />
                  </section>
                </>
              )}

              {activeTab === 'about' && (
                <>
                  {/* App Identity Banner */}
                  <section className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-4 flex items-center gap-3.5">
                    <BrandLogo className="w-11 h-11 shrink-0" />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2">
                        <span className="text-[14px] font-semibold text-[var(--text-primary)]">
                          {t('appName')}
                        </span>
                        {appVersion && (
                          <span className="px-2 py-0.5 rounded-full bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono text-[10px] text-[var(--text-secondary)]">
                            v{appVersion}
                          </span>
                        )}
                      </div>
                      <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">
                        {t('appTagline')}
                      </p>
                    </div>
                  </section>

                  {/* Software Update Card */}
                  <section
                    aria-label={t('updateTitle')}
                    className="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 p-4 space-y-3"
                  >
                    <div className="flex items-center justify-between gap-3">
                      <div className="flex items-center gap-2 text-[12px] font-medium text-[var(--text-primary)]">
                        <RefreshCw className="w-4 h-4 text-blue-500" />
                        <span>{t('updateTitle')}</span>
                      </div>
                      <div className="flex items-center gap-2">
                        <button
                          type="button"
                          onClick={openUpdateReleases}
                          className="h-7 px-2.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] inline-flex items-center gap-1.5 transition-colors"
                        >
                          <ExternalLink className="w-3 h-3" />
                          <span>{t('updateReleasePage')}</span>
                        </button>
                        <button
                          type="button"
                          disabled={!!updateAction || !!installedVersion}
                          onClick={checkForUpdate}
                          className="h-7 px-3 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[11px] font-medium inline-flex items-center gap-1.5 disabled:opacity-50 transition-colors"
                        >
                          <RefreshCw className={`h-3 w-3 ${updateAction === 'checking' ? 'animate-spin' : ''}`} />
                          <span>{t(updateAction === 'checking' ? 'updateChecking' : 'updateCheck')}</span>
                        </button>
                      </div>
                    </div>

                    <div aria-live="polite" className="space-y-2 text-[11px]">
                      {installedVersion && (
                        <div className="px-3 py-2 rounded-lg bg-emerald-500/10 border border-emerald-500/30 text-emerald-700 dark:text-emerald-300 flex items-center gap-2">
                          <CheckCircle2 className="w-4 h-4 shrink-0" />
                          <span>{t('updateInstalled', { version: installedVersion })}</span>
                        </div>
                      )}
                      {update && !installedVersion && !update.available && (
                        <div className="px-3 py-2 rounded-lg bg-emerald-500/10 border border-emerald-500/25 text-emerald-700 dark:text-emerald-300 flex items-center gap-2">
                          <CheckCircle2 className="w-4 h-4 shrink-0" />
                          <span>{t('updateCurrent')}</span>
                        </div>
                      )}
                      {update?.available && !installedVersion && (
                        <div className="px-3 py-2.5 rounded-lg bg-blue-500/10 border border-blue-500/30 space-y-2">
                          <div className="font-medium text-blue-700 dark:text-blue-300">
                            {t('updateAvailable', { version: update.latestVersion })}
                          </div>
                          {update.installPath && (
                            <p className="break-all text-[10px] font-mono text-[var(--text-muted)]">
                              {t('updateTarget', { path: update.installPath })}
                            </p>
                          )}
                          {update.installPath && (
                            <button
                              type="button"
                              disabled={!!updateAction}
                              onClick={() => installUpdate(update.latestVersion)}
                              className="h-7 px-3 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[11px] font-medium inline-flex items-center gap-1.5 disabled:opacity-60 transition-colors"
                            >
                              <Download className="w-3.5 h-3.5" />
                              <span>{t(updateAction === 'installing' ? 'updateInstalling' : 'updateInstall')}</span>
                            </button>
                          )}
                        </div>
                      )}
                      {updateError && (
                        <div className="px-3 py-2 rounded-lg bg-red-500/10 border border-red-500/30 text-red-600 dark:text-red-400 break-words">
                          {updateError}
                        </div>
                      )}
                    </div>
                  </section>
                </>
              )}
            </div>
          </div>
        </div>
      </div>
    </PresenceFrame>
  );
};
