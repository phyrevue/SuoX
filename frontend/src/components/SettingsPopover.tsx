import React, { useEffect, useRef, useState } from 'react';
import { MOTION_EXIT_MS, PresenceFrame, usePresenceState } from '../utils/motion';
import {
  ArrowLeftRight,
  Bot,
  Camera,
  Check,
  CheckCircle2,
  ChevronDown,
  Copy,
  Download,
  ExternalLink,
  FileCode2,
  Info,
  Keyboard,
  Languages,
  Minus,
  OctagonX,
  Palette,
  Plus,
  RefreshCw,
  SlidersHorizontal,
  Trash2,
  Type,
  X,
  Zap,
  Wind,
} from 'lucide-react';
import { api } from '../api/bridge';
import { redactAuditSummary } from '../state/workspaceStore';
import type {
  AgentAuditEntry,
  AgentPathRule,
  AgentSettings,
  AgentTier,
  ConflictPolicy,
  EditorCandidate,
  ServerToServerPolicy,
  Site,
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

type SettingsTab = 'appearance' | 'transfer' | 'editor' | 'agent' | 'about';

interface SettingsPopoverProps {
  open: boolean;
  appVersion: string;
  sites?: Site[];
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
    canvas: '#1d1d1c',
    surface: '#262624',
    border: '#3a3a37',
    accent: '#5d97db',
    text: '#f0eee9',
  },
  {
    id: 'light',
    labelKey: 'themeLight',
    canvas: '#fcfbf9',
    surface: '#f2f0ec',
    border: '#dcd8d0',
    accent: '#2c6fc2',
    text: '#22211e',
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
    className={`relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border-2 border-transparent transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent)] ${
      checked ? 'bg-[var(--accent-solid)]' : 'bg-[var(--border-strong)]'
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
  sites = [],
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
  const [agentSettings, setAgentSettings] = useState<AgentSettings>({
    enabled: false,
    tier: 'read_only',
    killGeneration: 0,
    allowLocal: true,
  });
  const [pathRules, setPathRules] = useState<AgentPathRule[]>([]);
  const [newRuleEndpoint, setNewRuleEndpoint] = useState('local');
  const [newRulePrefix, setNewRulePrefix] = useState('');
  const [newRuleMask, setNewRuleMask] = useState<'r' | 'rw'>('rw');
  const [mcpSnippet, setMcpSnippet] = useState('');
  const [copiedMcp, setCopiedMcp] = useState(false);
  const [agentNotice, setAgentNotice] = useState('');
  const [auditEntries, setAuditEntries] = useState<AgentAuditEntry[]>([]);
  const [auditLimit, setAuditLimit] = useState(20);
  const [auditLoading, setAuditLoading] = useState(false);

  const loadAuditLog = (limit: number) => {
    setAuditLoading(true);
    void api
      .listAgentAudit(limit)
      .then((rows) => setAuditEntries(rows ?? []))
      .catch(() => {})
      .finally(() => setAuditLoading(false));
  };

  useEffect(() => {
    if (!open || activeTab !== 'agent') return;
    setAgentNotice('');
    void api.getAgentSettings().then(setAgentSettings).catch(() => {});
    void api.listAgentPathRules('').then(setPathRules).catch(() => {});
    void api.getMCPConfigSnippet().then(setMcpSnippet).catch(() => {});
    loadAuditLog(auditLimit);
  }, [open, activeTab, auditLimit]);

  const updateAgentSettings = async (next: AgentSettings) => {
    setAgentNotice('');
    try {
      const saved = await api.saveAgentSettings(next);
      setAgentSettings(saved);
    } catch (err) {
      setAgentNotice(String(err));
    }
  };

  const handleAddPathRule = async () => {
    if (!newRulePrefix.trim()) return;
    setAgentNotice('');
    try {
      const saved = await api.saveAgentPathRule({
        id: '',
        endpointId: newRuleEndpoint,
        pathPrefix: newRulePrefix.trim(),
        opMask: newRuleMask,
        enabled: true,
      });
      setPathRules((prev) => [...prev, saved]);
      setNewRulePrefix('');
    } catch (err) {
      setAgentNotice(String(err));
    }
  };

  const handleDeletePathRule = async (id: string) => {
    try {
      await api.deleteAgentPathRule(id);
      setPathRules((prev) => prev.filter((r) => r.id !== id));
    } catch (err) {
      setAgentNotice(String(err));
    }
  };

  const handleKillSwitch = async () => {
    try {
      const next = await api.triggerAgentKillSwitch();
      setAgentSettings(next);
      setAgentNotice(t('agentKillDone'));
    } catch (err) {
      setAgentNotice(String(err));
    }
  };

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
    { id: 'agent', label: t('settingsTabAgent'), icon: <Bot className="w-3.5 h-3.5 shrink-0" /> },
    {
      id: 'about',
      label: t('settingsTabAbout'),
      icon: <Info className="w-3.5 h-3.5 shrink-0" />,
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
                        ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                    }`}
                  >
                    {item.icon}
                    <span className="truncate flex-1">{item.label}</span>
                    {item.badge && (
                      <span className="w-2 h-2 rounded-full bg-[var(--accent)] shrink-0" />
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
                                ? 'border-[var(--accent)] bg-[var(--accent-soft)] ring-1 ring-[var(--accent)]/30'
                                : 'border-[var(--border-subtle)] bg-[var(--bg-surface)] hover:border-[var(--border-strong)]'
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
                                <span className="w-4 h-4 rounded-full bg-[var(--accent-solid)] text-white flex items-center justify-center">
                                  <Check className="w-2.5 h-2.5 stroke-[3]" />
                                </span>
                              )}
                            </div>
                          </button>
                        );
                      })}
                    </div>
                  </section>

                  {/* Language & Display Inset Group */}
                  <div className="inset-group">
                    <div className="p-3.5 flex items-center justify-between gap-3">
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
                          className="w-full h-8 pl-3 pr-8 rounded-lg bg-[var(--bg-input)] border border-[var(--border-strong)] text-[12px] text-[var(--text-primary)] appearance-none cursor-pointer focus:outline-none focus:border-[var(--accent)] transition-colors"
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

                    <div className="p-3.5 space-y-3">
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
                              className="text-[11px] text-[var(--accent-text)] hover:underline"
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
                          className="flex-1 accent-[var(--accent-solid)] cursor-pointer"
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
                        className="px-3 py-1.5 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] flex items-center justify-between text-[var(--text-secondary)]"
                        style={{ fontSize: `${fontSize}px` }}
                      >
                        <span className="truncate font-sans text-[var(--text-primary)]">eval_report.md</span>
                        <span className="font-mono tabular-nums text-[var(--text-muted)] shrink-0 ml-3">14.8 KiB · 2026-12-28</span>
                      </div>
                    </div>

                    <div className="p-3.5 flex items-start justify-between gap-4">
                      <div className="flex items-start gap-2 min-w-0">
                        <Wind className="w-3.5 h-3.5 mt-0.5 shrink-0 text-[var(--text-muted)]" />
                        <div className="min-w-0">
                          <div className="text-[12px] font-medium text-[var(--text-primary)]">{t('settingsReduceMotion')}</div>
                          <p className="mt-0.5 text-[11px] leading-relaxed text-[var(--text-muted)]">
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
                    </div>
                  </div>
                </>
              )}

              {activeTab === 'transfer' && (
                <>
                  {/* Transfer Inset Group */}
                  <div className="inset-group">
                    <div className="p-4 flex items-start justify-between gap-4">
                      <div className="flex items-start gap-2.5 min-w-0">
                        <Camera className="w-4 h-4 text-[var(--text-muted)] shrink-0 mt-0.5" />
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
                    </div>

                    <div className="p-4 space-y-3.5">
                      <div className="flex items-start justify-between gap-4">
                        <div className="flex items-start gap-2.5 min-w-0">
                          <Zap className="w-4 h-4 text-[var(--text-muted)] shrink-0 mt-0.5" />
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
                                    ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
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
                              className="h-7 w-24 rounded-md border border-[var(--border-strong)] bg-[var(--bg-input)] pl-2.5 pr-9 font-mono text-[11px] text-[var(--text-primary)] focus:outline-none focus:border-[var(--accent)]"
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
                                      ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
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
                    </div>
                  </div>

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
                                ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--text-primary)] font-medium'
                                : 'border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-secondary)] hover:border-[var(--border-strong)]'
                            }`}
                          >
                            <span className="text-[11px] leading-snug">{t(opt.labelKey)}</span>
                            {selected && <Check className="w-3.5 h-3.5 text-[var(--accent-text)] shrink-0" />}
                          </button>
                        );
                      })}
                    </div>
                  </section>
                </>
              )}

              {activeTab === 'editor' && (
                <>
                  {/* Editor & Navigation Inset Group */}
                  <div className="inset-group">
                    <div className="p-4 space-y-3">
                      <div className="flex items-center gap-2 text-[12px] font-medium text-[var(--text-primary)]">
                        <FileCode2 className="w-4 h-4 text-[var(--text-muted)]" />
                        <span>{t('settingsEditor')}</span>
                      </div>
                      <div className="relative">
                        <input
                          value={editorCmd}
                          onChange={(e) => onChangeEditorCmd(e.target.value)}
                          placeholder={t('settingsEditorPh')}
                          className="w-full h-8 pl-3 pr-8 rounded-lg bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] font-mono text-[11px] focus:outline-none focus:border-[var(--accent)]"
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
                              ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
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
                                    ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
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
                            className="text-[var(--accent-text)] hover:underline shrink-0"
                          >
                            {t('settingsNoExtReset')}
                          </button>
                        </div>
                      )}
                    </div>

                    <div className="p-4 flex items-center justify-between gap-4">
                      <div className="flex items-start gap-2.5 min-w-0">
                        <Keyboard className="w-4 h-4 text-[var(--text-muted)] shrink-0 mt-0.5" />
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
                    </div>
                  </div>
                </>
              )}

              {activeTab === 'agent' && (
                <>
                  <div className="inset-group">
                    <div className="p-4 flex items-start justify-between gap-4">
                      <div className="min-w-0">
                        <div className="text-[12px] font-medium text-[var(--text-primary)]">
                          {t('agentEnableTitle')}
                        </div>
                        <p className="mt-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
                          {t('agentEnableDesc')}
                        </p>
                      </div>
                      <div className="pt-0.5">
                        <ToggleSwitch
                          checked={agentSettings.enabled}
                          onChange={(enabled) => void updateAgentSettings({ ...agentSettings, enabled })}
                          ariaLabel={t('agentEnableTitle')}
                        />
                      </div>
                    </div>

                    <div className="p-4 space-y-2.5">
                      <div className="text-[12px] font-medium text-[var(--text-primary)]">
                        {t('agentTierTitle')}
                      </div>
                      <div className="grid grid-cols-3 gap-2">
                        {(
                          [
                            ['read_only', 'agentTierReadOnly'],
                            ['read_transfer', 'agentTierReadTransfer'],
                            ['full_approval', 'agentTierFullApproval'],
                          ] as const
                        ).map(([tierVal, labelKey]) => {
                          const active = agentSettings.tier === tierVal;
                          return (
                            <button
                              key={tierVal}
                              type="button"
                              onClick={() =>
                                void updateAgentSettings({ ...agentSettings, tier: tierVal as AgentTier })
                              }
                              className={`px-2.5 py-2 rounded-lg border text-[11px] text-left transition-colors ${
                                active
                                  ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--text-primary)] font-medium'
                                  : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:border-[var(--border-strong)]'
                              }`}
                            >
                              {t(labelKey)}
                            </button>
                          );
                        })}
                      </div>
                      <p className="text-[11px] leading-relaxed text-[var(--text-muted)]">
                        {t('agentTierDesc')}
                      </p>
                    </div>

                    <div className="p-4 flex items-start justify-between gap-4">
                      <div className="min-w-0">
                        <div className="text-[12px] font-medium text-[var(--text-primary)]">
                          {t('agentAllowLocalTitle')}
                        </div>
                        <p className="mt-1 text-[11px] text-[var(--text-muted)]">
                          {t('agentAllowLocalDesc')}
                        </p>
                      </div>
                      <div className="pt-0.5">
                        <ToggleSwitch
                          checked={agentSettings.allowLocal}
                          onChange={(allowLocal) => void updateAgentSettings({ ...agentSettings, allowLocal })}
                          ariaLabel={t('agentAllowLocalTitle')}
                        />
                      </div>
                    </div>
                  </div>

                  {/* Path Prefix Allowlist */}
                  <div className="inset-group">
                    <div className="p-4 space-y-2.5">
                      <div>
                        <div className="text-[12px] font-medium text-[var(--text-primary)]">
                          {t('agentPathRulesTitle')}
                        </div>
                        <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">
                          {t('agentPathRulesDesc')}
                        </p>
                      </div>

                      <div className="flex items-center gap-1.5">
                        <select
                          value={newRuleEndpoint}
                          onChange={(e) => setNewRuleEndpoint(e.target.value)}
                          className="h-7 px-2 rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] text-[11px] text-[var(--text-primary)] focus:outline-none"
                        >
                          <option value="local">{t('localTabTitle')}</option>
                          {sites.map((s) => (
                            <option key={s.id} value={`sftp:${s.id}`}>
                              {s.name}
                            </option>
                          ))}
                        </select>
                        <input
                          value={newRulePrefix}
                          onChange={(e) => setNewRulePrefix(e.target.value)}
                          placeholder="/data/experiments"
                          className="flex-1 min-w-0 h-7 px-2.5 rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] font-mono text-[11px] text-[var(--text-primary)] focus:outline-none focus:border-[var(--accent)]"
                        />
                        <select
                          value={newRuleMask}
                          onChange={(e) => setNewRuleMask(e.target.value as 'r' | 'rw')}
                          className="h-7 px-1.5 rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] font-mono text-[11px] text-[var(--text-primary)]"
                        >
                          <option value="rw">rw</option>
                          <option value="r">r</option>
                        </select>
                        <button
                          type="button"
                          onClick={() => void handleAddPathRule()}
                          disabled={!newRulePrefix.trim()}
                          className="h-7 px-2.5 rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white text-[11px] disabled:opacity-40"
                        >
                          {t('agentAddRule')}
                        </button>
                      </div>

                      {pathRules.length > 0 && (
                        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] divide-y divide-[var(--border-subtle)]">
                          {pathRules.map((rule) => (
                            <div key={rule.id} className="px-2.5 py-1.5 flex items-center justify-between gap-2 text-[11px]">
                              <div className="flex items-center gap-2 min-w-0 font-mono">
                                <span className="text-[var(--text-muted)] shrink-0">{rule.endpointId}</span>
                                <span className="text-[var(--text-primary)] truncate">{rule.pathPrefix}</span>
                                <span className="px-1 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-muted)]">
                                  {rule.opMask}
                                </span>
                              </div>
                              <button
                                type="button"
                                onClick={() => void handleDeletePathRule(rule.id)}
                                className="p-0.5 text-[var(--text-muted)] hover:text-[var(--status-danger)]"
                              >
                                <Trash2 className="w-3.5 h-3.5" />
                              </button>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>

                    {/* MCP Config Snippet + Kill Switch */}
                    <div className="p-4 space-y-2.5">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-[12px] font-medium text-[var(--text-primary)]">
                          {t('agentMcpSnippetTitle')}
                        </span>
                        <button
                          type="button"
                          onClick={() => {
                            void api.copyText(mcpSnippet).then(() => {
                              setCopiedMcp(true);
                              window.setTimeout(() => setCopiedMcp(false), 1500);
                            });
                          }}
                          className="h-6 px-2 rounded-md border border-[var(--border-strong)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] inline-flex items-center gap-1"
                        >
                          {copiedMcp ? <Check className="w-3 h-3 text-[var(--status-ok)]" /> : <Copy className="w-3 h-3" />}
                          <span>{copiedMcp ? t('liveViewCopied') : t('agentCopySnippet')}</span>
                        </button>
                      </div>
                      <pre className="p-2.5 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono text-[10.5px] text-[var(--text-secondary)] overflow-x-auto select-text m-0">
                        {mcpSnippet}
                      </pre>
                    </div>

                    <div className="p-3.5 flex items-center justify-between gap-3">
                      <div className="text-[11px] text-[var(--text-muted)]">{t('agentKillDesc')}</div>
                      <button
                        type="button"
                        onClick={() => void handleKillSwitch()}
                        className="h-7 px-3 rounded-md border border-[var(--border-strong)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[var(--status-danger)] text-[11px] font-medium inline-flex items-center gap-1.5 shrink-0"
                      >
                        <OctagonX className="w-3.5 h-3.5" />
                        <span>{t('agentKillBtn')}</span>
                      </button>
                    </div>
                  </div>

                  {/* Audit Log */}
                  <div className="inset-group">
                    <div className="p-4 space-y-2.5">
                      <div className="flex items-start justify-between gap-3">
                        <div className="min-w-0">
                          <div className="text-[12px] font-medium text-[var(--text-primary)]">
                            {t('agentAuditTitle')}
                          </div>
                          <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">
                            {t('agentAuditDesc')}
                          </p>
                        </div>
                        <button
                          type="button"
                          onClick={() => loadAuditLog(auditLimit)}
                          disabled={auditLoading}
                          className="h-6 px-2 rounded-md border border-[var(--border-strong)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] inline-flex items-center gap-1 shrink-0 disabled:opacity-50"
                        >
                          <RefreshCw className={`w-3 h-3 ${auditLoading ? 'animate-spin' : ''}`} />
                          <span>{t('agentAuditRefresh')}</span>
                        </button>
                      </div>

                      {auditLoading && auditEntries.length === 0 ? (
                        <div className="px-3 py-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[11px] text-[var(--text-muted)]">
                          {t('agentAuditLoading')}
                        </div>
                      ) : auditEntries.length === 0 ? (
                        <div className="px-3 py-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[11px] text-[var(--text-muted)]">
                          {t('agentAuditEmpty')}
                        </div>
                      ) : (
                        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] divide-y divide-[var(--border-subtle)] max-h-56 overflow-y-auto">
                          {auditEntries.map((row) => {
                            const ts = new Date(row.ts * 1000);
                            const timeLabel = Number.isNaN(ts.getTime())
                              ? ''
                              : ts.toLocaleTimeString([], {
                                  hour: '2-digit',
                                  minute: '2-digit',
                                  second: '2-digit',
                                });
                            const isErr = row.outcome !== 'ok';
                            const policyTone =
                              row.policyResult === 'deny'
                                ? 'text-[var(--status-danger)]'
                                : row.policyResult === 'require_approval'
                                  ? 'text-[var(--status-warn)]'
                                  : 'text-[var(--status-ok)]';
                            return (
                              <div key={row.id} className="px-2.5 py-2 space-y-1 text-[11px]">
                                <div className="flex items-center justify-between gap-2">
                                  <div className="flex items-center gap-1.5 min-w-0 font-mono">
                                    <span className="text-[10px] tabular-nums text-[var(--text-muted)] shrink-0">
                                      {timeLabel}
                                    </span>
                                    <span className="text-[var(--text-primary)] font-medium truncate">
                                      {row.toolName}
                                    </span>
                                    <span className="text-[10px] text-[var(--text-muted)] truncate">
                                      {row.clientName}
                                    </span>
                                  </div>
                                  <div className="flex items-center gap-1.5 shrink-0 font-mono text-[10px]">
                                    <span className={policyTone}>{row.policyResult}</span>
                                    <span
                                      className={`px-1 rounded bg-[var(--bg-elevated)] ${
                                        isErr
                                          ? 'text-[var(--status-danger)]'
                                          : 'text-[var(--text-secondary)]'
                                      }`}
                                    >
                                      {isErr ? row.errorCode || row.outcome : 'ok'}
                                    </span>
                                    <span className="tabular-nums text-[var(--text-muted)]">
                                      {row.durationMs}ms
                                    </span>
                                  </div>
                                </div>
                                {(row.endpointId || row.pathSummary || row.approvalId) && (
                                  <div className="flex items-center justify-between gap-2 text-[10px] font-mono text-[var(--text-muted)]">
                                    <span className="truncate">
                                      {[row.endpointId, redactAuditSummary(row.pathSummary, 96)]
                                        .filter(Boolean)
                                        .join(' · ')}
                                    </span>
                                    {row.approvalId && (
                                      <span className="shrink-0 opacity-75">
                                        #{row.approvalId.slice(0, 8)}
                                      </span>
                                    )}
                                  </div>
                                )}
                              </div>
                            );
                          })}
                        </div>
                      )}

                      {auditEntries.length >= auditLimit && auditLimit < 200 && (
                        <button
                          type="button"
                          onClick={() => setAuditLimit((prev) => Math.min(200, prev + 30))}
                          className="w-full h-7 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)]"
                        >
                          {t('agentAuditLoadMore')}
                        </button>
                      )}
                    </div>
                  </div>

                  {agentNotice && (
                    <div className="px-3 py-2 rounded-lg bg-[var(--bg-surface)] border border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)]">
                      {agentNotice}
                    </div>
                  )}
                </>
              )}

              {activeTab === 'about' && (
                <>
                  {/* About & Updates Inset Group */}
                  <div className="inset-group">
                    <div className="p-4 flex items-center gap-3.5">
                      <BrandLogo className="w-10 h-10 shrink-0" />
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2">
                          <span className="text-[14px] font-semibold text-[var(--text-primary)]">
                            {t('appName')}
                          </span>
                          {appVersion && (
                            <span className="px-2 py-0.5 rounded-md bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono text-[10px] text-[var(--text-secondary)]">
                              v{appVersion}
                            </span>
                          )}
                        </div>
                        <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">
                          {t('appTagline')}
                        </p>
                      </div>
                    </div>

                    <section aria-label={t('updateTitle')} className="p-4 space-y-3">
                      <div className="flex items-center justify-between gap-3">
                        <div className="flex items-center gap-2 text-[12px] font-medium text-[var(--text-primary)]">
                          <RefreshCw className="w-4 h-4 text-[var(--text-muted)]" />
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
                            className="h-7 px-3 rounded-lg bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white text-[11px] font-medium inline-flex items-center gap-1.5 disabled:opacity-50 transition-colors"
                          >
                            <RefreshCw className={`h-3 w-3 ${updateAction === 'checking' ? 'animate-spin' : ''}`} />
                            <span>{t(updateAction === 'checking' ? 'updateChecking' : 'updateCheck')}</span>
                          </button>
                        </div>
                      </div>

                      <div aria-live="polite" className="space-y-2 text-[11px]">
                        {installedVersion && (
                          <div className="px-3 py-2 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[var(--status-ok)] flex items-center gap-2">
                            <CheckCircle2 className="w-4 h-4 shrink-0" />
                            <span>{t('updateInstalled', { version: installedVersion })}</span>
                          </div>
                        )}
                        {update && !installedVersion && !update.available && (
                          <div className="px-3 py-2 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[var(--status-ok)] flex items-center gap-2">
                            <CheckCircle2 className="w-4 h-4 shrink-0" />
                            <span>{t('updateCurrent')}</span>
                          </div>
                        )}
                        {update?.available && !installedVersion && (
                          <div className="px-3 py-2.5 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-strong)] space-y-2">
                            <div className="font-medium text-[var(--text-primary)]">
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
                                className="h-7 px-3 rounded-lg bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white text-[11px] font-medium inline-flex items-center gap-1.5 disabled:opacity-60 transition-colors"
                              >
                                <Download className="w-3.5 h-3.5" />
                                <span>{t(updateAction === 'installing' ? 'updateInstalling' : 'updateInstall')}</span>
                              </button>
                            )}
                          </div>
                        )}
                        {updateError && (
                          <div className="px-3 py-2 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[var(--status-danger)] break-words">
                            {updateError}
                          </div>
                        )}
                      </div>
                    </section>
                  </div>
                </>
              )}
            </div>
          </div>
        </div>
      </div>
    </PresenceFrame>
  );
};
