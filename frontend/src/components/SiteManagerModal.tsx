import React, { useRef, useState } from 'react';
import {
  ChevronDown,
  Download,
  Eye,
  EyeOff,
  Plug,
  Plus,
  Save,
  Server,
  ShieldCheck,
  Trash2,
  X,
} from 'lucide-react';
import type { AuthType, Site } from '../types/models';
import { useModalA11y } from '../utils/useModalA11y';
import { useI18n } from '../i18n';

interface SiteManagerModalProps {
  sites: Site[];
  onClose: () => void;
  onSaveSite: (site: Site, secret: string) => Promise<Site>;
  onDeleteSite: (siteId: string) => Promise<void>;
  onImportSSHConfig: () => Promise<number>;
  onConnectSite: (site: Site) => void;
}

const emptySite = (): Site => ({
  id: '',
  name: '',
  groupName: '',
  host: '',
  port: 22,
  username: 'root',
  authType: 'password',
  keyPath: '',
  defaultRemoteDir: '',
  allowS2SEphemeralKey: false,
  s2sPasswordInitiatorId: '',
  s2sPasswordInitiatorIds: [],
  conservativeMove: false,
  sftpCopyFullHash: false,
  agentOptIn: false,
});

const fieldInputCls =
  'w-full h-8 px-2.5 text-xs rounded-md bg-[var(--bg-input)] border border-[var(--border-strong)] text-[var(--text-primary)] placeholder:text-[var(--text-muted)]/70 focus:outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/15 transition-colors';

export const SiteManagerModal: React.FC<SiteManagerModalProps> = ({
  sites,
  onClose,
  onSaveSite,
  onDeleteSite,
  onImportSSHConfig,
  onConnectSite,
}) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  useModalA11y(containerRef, onClose);
  const [editing, setEditing] = useState<Site>(sites[0] ?? emptySite());
  const [secret, setSecret] = useState('');
  const [showSecret, setShowSecret] = useState(false);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<{ text: string; isError?: boolean } | null>(null);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const isPasswordPeer = editing.authType === 'password';
  const passwordInitiators = sites.filter((site) => site.id && site.id !== editing.id);
  const configuredPasswordInitiatorIds = editing.s2sPasswordInitiatorIds?.length
    ? editing.s2sPasswordInitiatorIds
    : editing.s2sPasswordInitiatorId ? [editing.s2sPasswordInitiatorId] : [];
  const passwordInitiatorIds = passwordInitiators
    .filter((site) => configuredPasswordInitiatorIds.includes(site.id))
    .map((site) => site.id);

  const selectSite = (site: Site) => {
    setEditing(site);
    setSecret('');
    setShowSecret(false);
    setNotice(null);
    setConfirmingDelete(false);
  };

  const handleDelete = async () => {
    setDeleting(true);
    setNotice(null);
    try {
      await onDeleteSite(editing.id);
      setConfirmingDelete(false);
      setEditing(emptySite());
    } catch (err) {
      setNotice({ text: String(err), isError: true });
    } finally {
      setDeleting(false);
    }
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editing.name.trim() || !editing.host.trim() || !editing.username.trim()) {
      setNotice({ text: t('smMissingFields'), isError: true });
      return;
    }
    setSaving(true);
    setNotice(null);
    try {
      const saved = await onSaveSite({
        ...editing,
        s2sPasswordInitiatorId: isPasswordPeer ? passwordInitiatorIds[0] ?? '' : '',
        s2sPasswordInitiatorIds: isPasswordPeer ? passwordInitiatorIds : [],
      }, secret);
      setEditing((current) => current.id === editing.id ? saved : current);
      setSecret('');
      setShowSecret(false);
      setNotice({ text: t('smSavedNotice') });
    } catch (err) {
      setNotice({ text: String(err), isError: true });
    } finally {
      setSaving(false);
    }
  };

  const handleImport = async () => {
    setNotice(null);
    try {
      const count = await onImportSSHConfig();
      setNotice({ text: count > 0 ? t('smImportCount', { count }) : t('smImportNone') });
    } catch (err) {
      setNotice({ text: String(err), isError: true });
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
        className="w-full max-w-4xl h-[610px] max-h-[90vh] bg-[var(--bg-surface)] border border-[var(--border-strong)] rounded-xl shadow-2xl flex flex-col overflow-hidden text-[var(--text-primary)]"
      >
        {/* Modal Header */}
        <div className="h-12 px-4 border-b border-[var(--border-subtle)] flex items-center justify-between gap-3 shrink-0 select-none">
          <div className="flex items-center gap-2 text-sm font-semibold leading-none">
            <Server className="w-4 h-4 text-[var(--text-muted)] shrink-0" />
            <span>{t('smTitle')}</span>
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={handleImport}
              className="h-7 px-2.5 text-xs leading-none rounded-md bg-[var(--bg-elevated)]/80 hover:bg-[var(--bg-elevated)] border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors inline-flex items-center gap-1.5"
            >
              <Download className="w-3.5 h-3.5 shrink-0" />
              <span>{t('smImportSSH')}</span>
            </button>
            <button
              type="button"
              onClick={onClose}
              className="h-7 w-7 rounded-md text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors inline-flex items-center justify-center"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>

        {/* Main Split Body */}
        <div className="flex flex-1 min-h-0">
          {/* Left site list */}
          <div className="w-64 border-r border-[var(--border-subtle)] flex flex-col bg-[var(--bg-canvas)] shrink-0">
            <div className="p-2.5 border-b border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={() => selectSite(emptySite())}
                className="w-full h-8 text-xs font-medium leading-none rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white transition-colors inline-flex items-center justify-center gap-1.5"
              >
                <Plus className="w-3.5 h-3.5 shrink-0" />
                <span>{t('smNewSite')}</span>
              </button>
            </div>

            <div className="flex-1 overflow-y-auto p-1.5 space-y-1">
              {sites.map((s) => {
                const isSelected = editing.id === s.id;
                return (
                  <div
                    key={s.id}
                    onClick={() => selectSite(s)}
                    style={{ backgroundColor: isSelected ? 'var(--bg-selected)' : undefined }}
                    className={`group relative px-2.5 py-2 rounded-md cursor-pointer flex items-center justify-between gap-2 transition-colors border ${
                      isSelected
                        ? 'border-[var(--accent-border)]'
                        : 'border-transparent hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <span
                          className="w-1.5 h-1.5 rounded-full shrink-0"
                          style={{ backgroundColor: isSelected ? 'var(--accent)' : 'var(--text-muted)' }}
                        />
                        <span className="text-xs font-medium truncate text-[var(--text-primary)]">{s.name}</span>
                        {s.groupName && (
                          <span className="px-1.5 py-px rounded text-[10px] leading-tight bg-[var(--bg-elevated)] text-[var(--text-muted)] shrink-0">
                            {s.groupName}
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] font-mono text-[var(--text-muted)] truncate pl-3">
                        {s.username}@{s.host}:{s.port}
                      </div>
                    </div>

                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        onConnectSite(s);
                        onClose();
                      }}
                      className="h-6 px-2 text-[11px] leading-none font-medium rounded-md bg-[var(--bg-elevated)] text-[var(--text-primary)] hover:opacity-90 border border-[var(--border-subtle)] transition-colors inline-flex items-center justify-center shrink-0"
                    >
                      {t('smConnect')}
                    </button>
                  </div>
                );
              })}

              {sites.length === 0 && (
                <div className="px-3 py-8 text-xs text-center text-[var(--text-muted)] leading-relaxed">
                  {t('smEmpty')}
                </div>
              )}
            </div>
          </div>

          {/* Right edit form + sticky footer */}
          <form onSubmit={handleSave} className="flex-1 flex flex-col min-w-0 min-h-0">
            <div className="flex-1 overflow-y-auto px-5 py-4 space-y-3.5 text-xs">
              <div className="grid grid-cols-2 gap-3">
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smName')}</span>
                  <input
                    value={editing.name}
                    onChange={(e) => setEditing({ ...editing, name: e.target.value })}
                    className={fieldInputCls}
                    placeholder={t('smNamePh')}
                  />
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smGroup')}</span>
                  <input
                    value={editing.groupName}
                    onChange={(e) => setEditing({ ...editing, groupName: e.target.value })}
                    className={fieldInputCls}
                    placeholder={t('smGroupPh')}
                  />
                </label>
              </div>

              <div className="grid grid-cols-4 gap-3">
                <label className="col-span-3 flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smHost')}</span>
                  <input
                    value={editing.host}
                    onChange={(e) => setEditing({ ...editing, host: e.target.value })}
                    className={`${fieldInputCls} font-mono`}
                    placeholder="192.168.1.10"
                  />
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smPort')}</span>
                  <input
                    type="number"
                    min={1}
                    max={65535}
                    value={editing.port}
                    onChange={(e) => setEditing({ ...editing, port: Number(e.target.value) || 22 })}
                    className={`${fieldInputCls} font-mono [appearance:textfield] [&::-webkit-outer-spin-button]:appearance-none [&::-webkit-inner-spin-button]:appearance-none`}
                  />
                </label>
              </div>

              <div className="grid grid-cols-2 gap-3">
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smUser')}</span>
                  <input
                    value={editing.username}
                    onChange={(e) => setEditing({ ...editing, username: e.target.value })}
                    className={`${fieldInputCls} font-mono`}
                  />
                </label>
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smDefaultDir')}</span>
                  <input
                    value={editing.defaultRemoteDir}
                    onChange={(e) => setEditing({ ...editing, defaultRemoteDir: e.target.value })}
                    placeholder={t('smDefaultDirPlaceholder')}
                    className={`${fieldInputCls} font-mono`}
                  />
                </label>
              </div>

              <div className="grid grid-cols-2 gap-3">
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smAuthType')}</span>
                  <div className="relative">
                    <select
                      value={editing.authType}
                      onChange={(e) => setEditing({ ...editing, authType: e.target.value as AuthType })}
                      className={`${fieldInputCls} appearance-none pr-8 cursor-pointer`}
                    >
                      <option value="password">{t('smAuthPassword')}</option>
                      <option value="key">{t('smAuthKey')}</option>
                      <option value="agent">{t('smAuthAgent')}</option>
                    </select>
                    <ChevronDown className="w-3.5 h-3.5 text-[var(--text-muted)] absolute right-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                  </div>
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">
                    {editing.authType === 'key' ? t('smSecretKeyLabel') : t('smSecretPwdLabel')}
                  </span>
                  <div className="relative">
                    <input
                      type={showSecret ? 'text' : 'password'}
                      disabled={editing.authType === 'agent'}
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                      className={`${fieldInputCls} pr-8 disabled:opacity-45 disabled:cursor-not-allowed`}
                      placeholder={editing.id ? t('smSecretKeepPh') : t('smSecretInputPh')}
                    />
                    {editing.authType !== 'agent' && (
                      <button
                        type="button"
                        onClick={() => setShowSecret((v) => !v)}
                        className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] inline-flex items-center justify-center"
                        tabIndex={-1}
                      >
                        {showSecret ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
                      </button>
                    )}
                  </div>
                </label>
              </div>

              {editing.authType === 'key' && (
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">{t('smKeyPath')}</span>
                  <input
                    value={editing.keyPath}
                    onChange={(e) => setEditing({ ...editing, keyPath: e.target.value })}
                    className={`${fieldInputCls} font-mono`}
                    placeholder="~/.ssh/id_ed25519"
                  />
                </label>
              )}

              {/* Security & Transfer Policies */}
              <div className="inset-group bg-[var(--bg-canvas)]">
                <div className="px-3.5 py-2.5 flex items-center gap-1.5 text-xs font-medium leading-none text-[var(--text-primary)]">
                  <ShieldCheck className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('smSecurityTitle')}</span>
                </div>

                <label className="flex items-start gap-2.5 px-3.5 py-2.5 hover:bg-[var(--bg-hover)] transition-colors cursor-pointer">
                  <span className="h-4 flex items-center shrink-0">
                    <input
                      type="checkbox"
                      checked={editing.allowS2SEphemeralKey}
                      onChange={(e) => setEditing({ ...editing, allowS2SEphemeralKey: e.target.checked })}
                      className="w-3.5 h-3.5 rounded accent-[var(--accent-solid)] cursor-pointer"
                    />
                  </span>
                  <span className="min-w-0">
                    <span className="block text-xs leading-4 text-[var(--text-primary)]">{t('smAllowS2S')}</span>
                    <span className="block text-[11px] leading-relaxed text-[var(--text-muted)] mt-0.5">
                      {t('smAllowS2SDesc')}
                    </span>
                  </span>
                </label>

                {isPasswordPeer && (
                  <div className="block px-3.5 py-2.5 space-y-1.5">
                    <span className="block text-xs leading-4 text-[var(--text-primary)]">{t('smPasswordDirect')}</span>
                    <div className="max-h-32 overflow-y-auto rounded-md border border-[var(--border-strong)] bg-[var(--bg-input)]">
                      {passwordInitiators.length === 0 ? (
                        <div className="px-2.5 py-2 text-[11px] text-[var(--text-muted)]">
                          {t('smPasswordDirectDisabled')}
                        </div>
                      ) : passwordInitiators.map((site) => {
                        const checked = passwordInitiatorIds.includes(site.id);
                        return (
                          <label
                            key={site.id}
                            className="flex items-start gap-2 px-2.5 py-1.5 cursor-pointer hover:bg-[var(--bg-hover)]"
                          >
                            <input
                              type="checkbox"
                              checked={checked}
                              onChange={() => {
                                const next = checked
                                  ? passwordInitiatorIds.filter((id) => id !== site.id)
                                  : [...passwordInitiatorIds, site.id];
                                setEditing({
                                  ...editing,
                                  s2sPasswordInitiatorId: next[0] ?? '',
                                  s2sPasswordInitiatorIds: next,
                                });
                              }}
                              className="mt-0.5 h-3.5 w-3.5 rounded accent-[var(--accent-solid)] cursor-pointer"
                            />
                            <span className="min-w-0 text-[11px] leading-4 text-[var(--text-primary)]">
                              {site.name} ({site.username} · {site.host}:{site.port})
                            </span>
                          </label>
                        );
                      })}
                    </div>
                    <span className="block text-[11px] leading-relaxed text-[var(--text-muted)]">
                      {t('smPasswordDirectDesc')}
                    </span>
                  </div>
                )}

                <label className="flex items-start gap-2.5 px-3.5 py-2.5 hover:bg-[var(--bg-hover)] transition-colors cursor-pointer">
                  <span className="h-4 flex items-center shrink-0">
                    <input
                      type="checkbox"
                      checked={editing.conservativeMove}
                      onChange={(e) => setEditing({ ...editing, conservativeMove: e.target.checked })}
                      className="w-3.5 h-3.5 rounded accent-[var(--accent-solid)] cursor-pointer"
                    />
                  </span>
                  <span className="min-w-0">
                    <span className="block text-xs leading-4 text-[var(--text-primary)]">{t('smConservativeMove')}</span>
                    <span className="block text-[11px] leading-relaxed text-[var(--text-muted)] mt-0.5">
                      {t('smConservativeMoveDesc')}
                    </span>
                  </span>
                </label>

                <label className="flex items-start gap-2.5 px-3.5 py-2.5 hover:bg-[var(--bg-hover)] transition-colors cursor-pointer">
                  <span className="h-4 flex items-center shrink-0">
                    <input
                      type="checkbox"
                      checked={editing.sftpCopyFullHash}
                      onChange={(e) => setEditing({ ...editing, sftpCopyFullHash: e.target.checked })}
                      className="w-3.5 h-3.5 rounded accent-[var(--accent-solid)] cursor-pointer"
                    />
                  </span>
                  <span className="min-w-0">
                    <span className="block text-xs leading-4 text-[var(--text-primary)]">{t('smSftpCopyFullHash')}</span>
                    <span className="block text-[11px] leading-relaxed text-[var(--text-muted)] mt-0.5">
                      {t('smSftpCopyFullHashDesc')}
                    </span>
                  </span>
                </label>

                <label className="flex items-start gap-2.5 px-3.5 py-2.5 hover:bg-[var(--bg-hover)] transition-colors cursor-pointer">
                  <span className="h-4 flex items-center shrink-0">
                    <input
                      type="checkbox"
                      checked={!!editing.agentOptIn}
                      onChange={(e) => setEditing({ ...editing, agentOptIn: e.target.checked })}
                      className="w-3.5 h-3.5 rounded accent-[var(--accent-solid)] cursor-pointer"
                    />
                  </span>
                  <span className="min-w-0">
                    <span className="block text-xs leading-4 text-[var(--text-primary)]">{t('smAllowAgent')}</span>
                    <span className="block text-[11px] leading-relaxed text-[var(--text-muted)] mt-0.5">
                      {t('smAllowAgentDesc')}
                    </span>
                  </span>
                </label>
              </div>

              {notice && (
                <div
                  className={`px-3 py-2 rounded-md text-xs border ${
                    notice.isError
                      ? 'bg-rose-500/10 border-rose-500/30 text-rose-600 dark:text-rose-300'
                      : 'bg-blue-500/10 border-blue-500/30 text-blue-600 dark:text-blue-300'
                  }`}
                >
                  {notice.text}
                </div>
              )}

              {confirmingDelete && editing.id && (
                <div className="p-3 rounded-lg border border-rose-500/40 bg-rose-500/10 space-y-2.5">
                  <div className="text-xs text-rose-600 dark:text-rose-300 leading-relaxed">
                    {t('smDeleteSiteConfirm', { name: editing.name })}
                  </div>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      disabled={deleting}
                      onClick={handleDelete}
                      className="h-7 px-3 text-xs leading-none rounded-md bg-rose-600 hover:bg-rose-500 text-white disabled:opacity-50 inline-flex items-center"
                    >
                      {t('dlgDeleteConfirm')}
                    </button>
                    <button
                      type="button"
                      onClick={() => setConfirmingDelete(false)}
                      className="h-7 px-3 text-xs leading-none rounded-md bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] inline-flex items-center"
                    >
                      {t('dlgCancel')}
                    </button>
                  </div>
                </div>
              )}
            </div>

            {/* Sticky Bottom Footer Bar */}
            <div className="px-5 py-3 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] flex items-center justify-between gap-2 shrink-0">
              {editing.id ? (
                <button
                  type="button"
                  onClick={() => {
                    setNotice(null);
                    setConfirmingDelete(true);
                  }}
                  className="h-8 px-3 text-xs leading-none rounded-md bg-rose-500/12 text-rose-600 dark:text-rose-300 hover:bg-rose-500/20 border border-rose-500/20 transition-colors inline-flex items-center gap-1.5"
                >
                  <Trash2 className="w-3.5 h-3.5 shrink-0" />
                  <span>{t('smDeleteSite')}</span>
                </button>
              ) : (
                <div />
              )}

              <div className="flex items-center gap-2">
                {editing.id && (
                  <button
                    type="button"
                    onClick={() => {
                      onConnectSite(editing);
                      onClose();
                    }}
                    className="h-8 px-3.5 text-xs font-medium leading-none rounded-md bg-[var(--bg-elevated)] hover:opacity-90 border border-[var(--border-strong)] text-[var(--text-primary)] transition-colors inline-flex items-center gap-1.5"
                  >
                    <Plug className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                    <span>{t('smConnectThis')}</span>
                  </button>
                )}
                <button
                  type="submit"
                  disabled={saving}
                  className="h-8 px-4 text-xs font-medium leading-none rounded-md bg-[var(--accent-solid)] hover:bg-[var(--accent-solid-hover)] text-white disabled:opacity-50 transition-colors inline-flex items-center gap-1.5"
                >
                  <Save className="w-3.5 h-3.5 shrink-0" />
                  <span>{saving ? t('smSaving') : t('smSaveSite')}</span>
                </button>
              </div>
            </div>
          </form>
        </div>
      </div>
    </div>
  );
};
