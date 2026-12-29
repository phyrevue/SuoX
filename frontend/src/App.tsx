import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Command,
  FileCode2,
  GitCompare,
  KeyRound,
  Link,
  Moon,
  PanelLeft,
  Server,
  Settings,
  Sun,
  X,
} from 'lucide-react';
import { api } from './api/bridge';
import { getStoredPref, setStoredPref } from './utils/storage';
import { moveTabBetweenPanes } from './utils/tabOrder';
import { COMPLETED_STATES, STOPPED_STATES } from './constants/states';
import { FILE_ROW_HEIGHT } from './constants/ui';
import { transferStore } from './state/transferStore';
import {
  WorkspaceCommandDeduper,
  buildWorkspaceSnapshot,
  isValidWorkspaceCommand,
} from './state/workspaceStore';
import type {
  AgentActivityStatus,
  AgentApprovalPrompt,
  ConflictPolicy,
  EditSessionInfo,
  EditorCandidate,
  Entry,
  HostKeyError,
  PaneTab,
  RouteMode,
  ServerToServerPolicy,
  Site,
  SortKey,
  TableColumnConfig,
  TaskKind,
  ThemeName,
} from './types/models';
import { FilePane, type DragPayload, type PaneHandlers } from './components/FilePane';
import { TransferDrawer, type TaskActions } from './components/TransferDrawer';
import {
  DEFAULT_FONT_SIZE,
  MAX_FONT_SIZE,
  MIN_FONT_SIZE,
  SettingsPopover,
} from './components/SettingsPopover';
import { SiteManagerModal } from './components/SiteManagerModal';
import { SyncDiffModal } from './components/SyncDiffModal';
import { TooltipLayer } from './components/TooltipLayer';
import { OpenWithDialog } from './components/OpenWithDialog';
import { LiveViewModal } from './components/LiveViewModal';
import { BrandLogo } from './components/BrandLogo';
import { SitesSidebar } from './components/SitesSidebar';
import { AgentApprovalDialog } from './components/AgentApprovalDialog';
import {
  CommandPalette,
  CompressDialog,
  ConfirmDeleteDialog,
  HostKeyDialog,
  InputDialog,
  VaultUnlockModal,
} from './components/Dialogs';
import type { ArchiveFormat } from './utils/archive';
import { formatBytes, getVisibleSortedEntries, hasFileExtension, isSingleName, joinPath, parentDir } from './utils/format';
import { loadColumnConfig, saveColumnConfig } from './utils/columns';
import { createLatestRequests } from './utils/latestRequest';
import { Presence } from './utils/motion';
import { useI18n } from './i18n';

let tabCounter = 1;
function makeLocalTab(homeDir: string): PaneTab {
  const initial = homeDir || '/';
  return {
    id: `tab-${tabCounter++}`,
    title: 'Local',
    endpointId: 'local',
    path: initial,
    history: [initial],
    historyIndex: 0,
    entries: [],
    loading: false,
    showHidden: false,
    filter: '',
    sortBy: 'name',
    sortAsc: true,
    selectedPaths: [],
    focusedIndex: -1,
  };
}

export const App: React.FC = () => {
  const [directoryRequests] = useState(createLatestRequests);
  const [uiRequests] = useState(createLatestRequests);
  const { locale, setLocale, t } = useI18n();

  const [homeDir, setHomeDir] = useState('/');
  const [appVersion, setAppVersion] = useState('');
  const [activeSide, setActiveSide] = useState<'left' | 'right'>('left');
  const [leftTabs, setLeftTabs] = useState<PaneTab[]>(() => [makeLocalTab('/')]);
  const [rightTabs, setRightTabs] = useState<PaneTab[]>(() => [makeLocalTab('/')]);
  const [leftActiveId, setLeftActiveId] = useState<string>(() => leftTabs[0].id);
  const [rightActiveId, setRightActiveId] = useState<string>(() => rightTabs[0].id);
  const [splitPct, setSplitPct] = useState(50);

  const [sites, setSites] = useState<Site[]>([]);
  const [conflictPolicy, setConflictPolicy] = useState<ConflictPolicy>(() => {
    const saved = getStoredPref('conflict-policy') as ConflictPolicy | null;
    if (saved && ['resume', 'overwrite', 'skip', 'rename'].includes(saved)) return saved;
    return 'resume';
  });
  const [preferSnapshotDownload, setPreferSnapshotDownload] = useState(
    () => getStoredPref('snapshot-downloads') !== '0',
  );
  const [fileClipboard, setFileClipboard] = useState<{ endpointId: string; paths: string[] } | null>(null);
  const [serverToServer, setServerToServer] = useState<ServerToServerPolicy>(() => {
    const minBytes = Number(getStoredPref('s2s-min-bytes'));
    const maxConcurrentRaw = Number(getStoredPref('s2s-max-concurrent'));
    const maxConcurrent =
      Number.isInteger(maxConcurrentRaw) && maxConcurrentRaw >= 1 && maxConcurrentRaw <= 8
        ? maxConcurrentRaw
        : 4;
    return {
      disabled: getStoredPref('s2s-enabled') === '0',
      minBytes: Number.isSafeInteger(minBytes) && minBytes >= 0 ? minBytes : 0,
      maxConcurrent,
    };
  });

  const [showSiteManager, setShowSiteManager] = useState(false);
  const [showSitesSidebar, setShowSitesSidebar] = useState(
    () => getStoredPref('sites-sidebar-open') === '1',
  );
  const [localBookmarks, setLocalBookmarks] = useState<string[]>(() => {
    try {
      const raw = getStoredPref('local-bookmarks');
      if (raw) {
        const parsed = JSON.parse(raw);
        if (Array.isArray(parsed)) return parsed.filter((x): x is string => typeof x === 'string' && x.length > 0);
      }
    } catch {
      // Ignore malformed bookmarks.
    }
    return [];
  });
  const [showPalette, setShowPalette] = useState(false);
  const [showSyncDiff, setShowSyncDiff] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const settingsBtnRef = useRef<HTMLButtonElement>(null);
  const [syncBrowsing, setSyncBrowsing] = useState(false);
  const [vimMode, setVimMode] = useState(() => getStoredPref('vim-mode') === '1');
  const [reduceMotion, setReduceMotion] = useState(() => getStoredPref('reduce-motion') === '1');
  const [fontSize, setFontSize] = useState<number>(() => {
    const raw = Number(getStoredPref('font-size'));
    if (Number.isFinite(raw) && raw >= MIN_FONT_SIZE && raw <= MAX_FONT_SIZE) return Math.round(raw);
    return DEFAULT_FONT_SIZE;
  });
  const [editorCmd, setEditorCmd] = useState<string>(() => getStoredPref('editor-cmd') ?? '');
  const [noExtEditorCmd, setNoExtEditorCmd] = useState<string>(
    () => getStoredPref('noext-editor-cmd') ?? '',
  );
  const [detectedEditors, setDetectedEditors] = useState<EditorCandidate[]>([]);
  const [columnConfig, setColumnConfig] = useState<TableColumnConfig>(() => loadColumnConfig());
  const [theme, setTheme] = useState<ThemeName>(() => {
    const saved = getStoredPref('theme') as ThemeName | null;
    if (saved && ['dark', 'light', 'catppuccin', 'nord'].includes(saved)) return saved;
    return 'dark';
  });

  const [editSessions, setEditSessions] = useState<EditSessionInfo[]>([]);
  const [agentStatus, setAgentStatus] = useState<AgentActivityStatus>({
    enabled: false,
    tier: 'read_only',
    killGeneration: 0,
    activeCalls: 0,
    pendingApprovals: [],
  });
  const [approvalQueue, setApprovalQueue] = useState<AgentApprovalPrompt[]>([]);
  const [vaultPrompt, setVaultPrompt] = useState<{ hasFile: boolean } | null>(null);
  const [hostKeyPrompt, setHostKeyPrompt] = useState<{
    error: HostKeyError;
    site: Site;
    side: 'left' | 'right';
    reconnectTab?: PaneTab;
  } | null>(null);

  // Themed modal dialogs (replaces native browser prompt/confirm).
  const [mkdirModal, setMkdirModal] = useState<{ side: 'left' | 'right'; tab: PaneTab } | null>(null);
  const [newFileModal, setNewFileModal] = useState<{ side: 'left' | 'right'; tab: PaneTab } | null>(null);
  const [liveViewModal, setLiveViewModal] = useState<{ tab: PaneTab; entry: Entry } | null>(null);
  const closeLiveView = useCallback(() => setLiveViewModal(null), []);
  const [renameModal, setRenameModal] = useState<{ side: 'left' | 'right'; tab: PaneTab; entry: Entry } | null>(null);
  const [deleteModal, setDeleteModal] = useState<{ side: 'left' | 'right'; tab: PaneTab; entries: Entry[] } | null>(null);
  const [compressModal, setCompressModal] = useState<{ side: 'left' | 'right'; tab: PaneTab; entries: Entry[] } | null>(null);
  const [openWithModal, setOpenWithModal] = useState<{
    tab: PaneTab;
    entry: Entry;
    isNoExtension: boolean;
  } | null>(null);

  const [predictedDrop, setPredictedDrop] = useState<{ side: 'left' | 'right'; route: RouteMode } | null>(null);
  const [toast, setToast] = useState<string>('');
  const deletingPathsRef = useRef<Set<string>>(new Set());
  const openingEditKeysRef = useRef<Set<string>>(new Set());
  const [focusPathSignal, setFocusPathSignal] = useState(0);
  const [focusFilterSignal, setFocusFilterSignal] = useState(0);

  // Keep refs to the latest values so callbacks stay referentially stable and
  // memoized panes only re-render when their own data changes.
  const rowHeight = Math.max(FILE_ROW_HEIGHT, Math.round(fontSize * 2));

  const tabsRef = useRef({ leftTabs, rightTabs, leftActiveId, rightActiveId });
  tabsRef.current = { leftTabs, rightTabs, leftActiveId, rightActiveId };
  const sitesRef = useRef(sites);
  sitesRef.current = sites;
  const uiRef = useRef({ syncBrowsing, conflictPolicy, preferSnapshotDownload, serverToServer, editorCmd, noExtEditorCmd, homeDir, t });
  uiRef.current = { syncBrowsing, conflictPolicy, preferSnapshotDownload, serverToServer, editorCmd, noExtEditorCmd, homeDir, t };

  useEffect(() => {
    const title = t('appName');
    document.title = title;
    void api.setWindowTitle(title);
  }, [locale, t]);

  // Apply theme attribute & Tailwind `dark` class cleanly for Light/Dark modes.
  useEffect(() => {
    setStoredPref('theme', theme);
    document.documentElement.setAttribute('data-theme', theme);
    document.documentElement.classList.toggle('dark', theme !== 'light');
  }, [theme]);

  // Forced reduced motion; otherwise the CSS follows prefers-reduced-motion.
  useEffect(() => {
    setStoredPref('reduce-motion', reduceMotion ? '1' : '0');
    if (reduceMotion) document.documentElement.dataset.motion = 'reduce';
    else delete document.documentElement.dataset.motion;
  }, [reduceMotion]);

  useEffect(() => {
    setStoredPref('conflict-policy', conflictPolicy);
  }, [conflictPolicy]);

  useEffect(() => {
    setStoredPref('snapshot-downloads', preferSnapshotDownload ? '1' : '0');
  }, [preferSnapshotDownload]);

  useEffect(() => {
    const maxConcurrent = serverToServer.maxConcurrent ?? 4;
    setStoredPref('s2s-enabled', serverToServer.disabled ? '0' : '1');
    setStoredPref('s2s-min-bytes', String(serverToServer.minBytes));
    setStoredPref('s2s-max-concurrent', String(maxConcurrent));
    void api.setS2SMaxConcurrent(maxConcurrent);
  }, [serverToServer]);

  useEffect(() => {
    setStoredPref('vim-mode', vimMode ? '1' : '0');
  }, [vimMode]);

  useEffect(() => {
    setStoredPref('sites-sidebar-open', showSitesSidebar ? '1' : '0');
  }, [showSitesSidebar]);

  useEffect(() => {
    try {
      setStoredPref('local-bookmarks', JSON.stringify(localBookmarks));
    } catch {
      // Ignore storage quota errors.
    }
  }, [localBookmarks]);

  useEffect(() => {
    setStoredPref('font-size', String(fontSize));
  }, [fontSize]);

  useEffect(() => {
    setStoredPref('editor-cmd', editorCmd);
  }, [editorCmd]);

  useEffect(() => {
    setStoredPref('noext-editor-cmd', noExtEditorCmd);
  }, [noExtEditorCmd]);

  useEffect(() => {
    saveColumnConfig(columnConfig);
  }, [columnConfig]);

  const toastTimer = useRef<number | null>(null);
  const showToast = useCallback((msg: string, durationMs = 4200) => {
    setToast(msg);
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current);
    if (durationMs <= 0) {
      toastTimer.current = null;
      return;
    }
    toastTimer.current = window.setTimeout(() => {
      toastTimer.current = null;
      setToast((cur) => (cur === msg ? '' : cur));
    }, durationMs);
  }, []);

  useEffect(() => () => {
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current);
  }, []);

  const updateTab = useCallback(
    (side: 'left' | 'right', tabId: string, updater: (cur: PaneTab) => PaneTab) => {
      const setter = side === 'left' ? setLeftTabs : setRightTabs;
      setter((prev) => prev.map((x) => (x.id === tabId ? updater(x) : x)));
    },
    [],
  );

  const loadDirectory = useCallback(
    async (
      side: 'left' | 'right',
      tabId: string,
      endpointId: string,
      dirPath: string,
      recordHistory = true,
    ): Promise<'loaded' | 'failed' | 'stale'> => {
      const isLatest = directoryRequests.start(tabId);
      updateTab(side, tabId, (cur) => {
        let history = cur.history;
        let historyIndex = cur.historyIndex;
        if (recordHistory && cur.path !== dirPath) {
          history = [...cur.history.slice(0, cur.historyIndex + 1), dirPath];
          historyIndex = history.length - 1;
        }
        return {
          ...cur,
          path: dirPath,
          history,
          historyIndex,
          entries: cur.path === dirPath ? cur.entries : [],
          selectedPaths: cur.path === dirPath ? cur.selectedPaths : [],
          focusedIndex: cur.path === dirPath ? cur.focusedIndex : -1,
          loading: true,
          error: undefined,
        };
      });
      try {
        const entries = await api.listDir(endpointId, dirPath);
        if (!isLatest()) return 'stale';
        updateTab(side, tabId, (cur) => {
          if (!isLatest()) return cur;
          const list = entries ?? [];
          // A same-directory refresh keeps the user's selection for paths that still exist.
          const sameDir = cur.path === dirPath;
          const present = new Set(list.map((e) => e.path));
          return {
            ...cur,
            path: dirPath,
            entries: list,
            loading: false,
            selectedPaths: sameDir ? cur.selectedPaths.filter((p) => present.has(p)) : [],
            focusedIndex: sameDir ? Math.min(cur.focusedIndex, list.length - 1) : -1,
          };
        });
        return 'loaded';
      } catch (err) {
        if (!isLatest()) return 'stale';
        const rawErr = String(err);
        const siteName =
          sitesRef.current.find((s) => `sftp:${s.id}` === endpointId)?.name ||
          (side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs).find((x) => x.id === tabId)?.title ||
          endpointId;
        const friendlyErr =
          endpointId.startsWith('sftp:') && /is not connected|connection lost|broken pipe|connection reset|unexpected eof|timed out|timeout/i.test(rawErr)
            ? uiRef.current.t('siteDisconnectedBanner', { site: siteName })
            : rawErr;
        updateTab(side, tabId, (cur) => isLatest() ? ({
          ...cur,
          loading: false,
          error: friendlyErr,
        }) : cur);
        return 'failed';
      }
    },
    [directoryRequests, updateTab],
  );

  const getActiveTab = useCallback((side: 'left' | 'right'): PaneTab | undefined => {
    const { leftTabs: lt, rightTabs: rt, leftActiveId: la, rightActiveId: ra } = tabsRef.current;
    const list = side === 'left' ? lt : rt;
    const aid = side === 'left' ? la : ra;
    return list.find((x) => x.id === aid) ?? list[0];
  }, []);

  const refreshActivePanes = useCallback(() => {
    const lt = getActiveTab('left');
    const rt = getActiveTab('right');
    if (lt) loadDirectory('left', lt.id, lt.endpointId, lt.path, false);
    if (rt) loadDirectory('right', rt.id, rt.endpointId, rt.path, false);
  }, [getActiveTab, loadDirectory]);

  const refreshAfterFileOperation = useCallback(
    (side: 'left' | 'right', previous: PaneTab) => {
      const tabs = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
      const tab = tabs.find((candidate) => candidate.id === previous.id);
      if (tab?.endpointId === previous.endpointId && tab.path === previous.path) {
        void loadDirectory(side, tab.id, tab.endpointId, tab.path, false);
      }
    },
    [loadDirectory],
  );

  // Xftp-style Synchronized Browsing: navigating into a child dir or up to parent mirrors in the opposite pane.
  const navigateWithSync = useCallback(
    async (side: 'left' | 'right', tabId: string, newPath: string) => {
      const curList = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
      const curTab = curList.find((x) => x.id === tabId);
      if (!curTab) return;
      const oldPath = curTab.path;
      const oppSide = side === 'left' ? 'right' : 'left';
      const oppTab = getActiveTab(oppSide);
      const ok = await loadDirectory(side, tabId, curTab.endpointId, newPath, true);
      if (ok !== 'loaded' || !uiRef.current.syncBrowsing || !oppTab) return;
      const latest = tabsRef.current;
      const oppositeTabs = oppSide === 'left' ? latest.leftTabs : latest.rightTabs;
      const oppositeId = oppSide === 'left' ? latest.leftActiveId : latest.rightActiveId;
      if (oppositeId !== oppTab.id || !oppositeTabs.some((tab) => tab.id === oppositeId && tab.path === oppTab.path)) return;

      let oppNextPath: string | null = null;
      if (newPath === parentDir(oldPath) && oldPath !== '/') {
        oppNextPath = parentDir(oppTab.path);
      } else if (parentDir(newPath) === oldPath) {
        const childName = newPath.replace(/\/+$/, '').split('/').pop() || '';
        if (childName) {
          oppNextPath = joinPath(oppTab.path, childName);
        }
      }
      if (oppNextPath && oppNextPath !== oppTab.path) {
        const oppOk = await loadDirectory(oppSide, oppTab.id, oppTab.endpointId, oppNextPath, true);
        if (oppOk === 'failed') {
          showToast(uiRef.current.t('toastSyncBrowseMiss', { dir: oppNextPath }));
        }
      }
    },
    [getActiveTab, loadDirectory, showToast],
  );

  const handleHistoryMove = useCallback(
    (side: 'left' | 'right', tabId: string, delta: number) => {
      const list = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
      const tab = list.find((x) => x.id === tabId);
      if (!tab) return;
      const nextIdx = tab.historyIndex + delta;
      if (nextIdx < 0 || nextIdx >= tab.history.length) return;
      const targetPath = tab.history[nextIdx];
      updateTab(side, tabId, (cur) => ({ ...cur, historyIndex: nextIdx }));
      void loadDirectory(side, tabId, tab.endpointId, targetPath, false);
    },
    [loadDirectory, updateTab],
  );

  const refreshEditSessions = useCallback(async () => {
    const isLatest = uiRequests.start('editSessions');
    try {
      const list = await api.listEditSessions();
      if (isLatest()) setEditSessions(list ?? []);
    } catch {
      // Ignore refresh failure if backend is closing.
    }
  }, [uiRequests]);

  const runTaskAction = useCallback(
    async (action: () => Promise<void>) => {
      try {
        await action();
        void transferStore.refresh();
      } catch (err) {
        showToast(uiRef.current.t('toastTaskActionFailed', { err: String(err) }));
      }
    },
    [showToast],
  );

  // Initial bootstrap and runtime event subscriptions.
  useEffect(() => {
    let mounted = true;
    (async () => {
      try {
        const info = await api.getBootstrapInfo();
        if (!mounted) return;
        const h = info.homeDir || '/';
        setAppVersion(info.appVersion);
        setHomeDir(h);
        setSites(info.sites ?? []);
        transferStore.setTasks(info.tasks ?? []);
        if (info.vaultMode === 'local_vault' && !info.vaultUnlocked) {
          setVaultPrompt({ hasFile: info.hasVaultFile });
        }
        if (info.initError) {
          showToast(uiRef.current.t('toastInitError', { err: info.initError }));
        }
        const firstLeft = tabsRef.current.leftTabs[0].id;
        const firstRight = tabsRef.current.rightTabs[0].id;
        updateTab('left', firstLeft, (cur) => ({ ...cur, path: h, history: [h], historyIndex: 0 }));
        updateTab('right', firstRight, (cur) => ({ ...cur, path: h, history: [h], historyIndex: 0 }));
        void loadDirectory('left', firstLeft, 'local', h, false);
        void loadDirectory('right', firstRight, 'local', h, false);
        try {
          const editors = await api.detectEditors();
          if (mounted) setDetectedEditors(editors ?? []);
        } catch {
          // Ignore editor detection failure.
        }
      } catch (err) {
        showToast(String(err));
      }
    })();

    const unsub = api.onTransferProgress((ev) => {
      transferStore.applyProgress(ev);
      if (STOPPED_STATES.has(ev.state)) {
        void transferStore.refresh();
      }
      // Refresh both panes precisely when a transfer actually finishes committing.
      if (COMPLETED_STATES.has(ev.state)) {
        refreshActivePanes();
      }
    });

    const unsubSync = api.onTransferSync(() => {
      void transferStore.refresh();
    });

    const unsubEdit = api.onEditEvent((ev) => {
      if (ev.status === 'downloading') {
        const name = ev.remotePath.split('/').filter(Boolean).pop() || ev.remotePath;
        const done = ev.downloadedBytes ?? 0;
        const total = ev.totalBytes ?? 0;
        const msg =
          total > 0
            ? uiRef.current.t('toastEditDownloadingProgress', {
                name,
                pct: Math.min(100, Math.round((done / total) * 100)),
                done: formatBytes(done),
                total: formatBytes(total),
              })
            : uiRef.current.t('toastEditDownloading', { name });
        showToast(msg, 0);
        return;
      }
      if (ev.message) {
        showToast(ev.message);
      }
      void refreshEditSessions();
    });

    const unsubDisconn = api.onSiteDisconnected((ev) => {
      const endpointId = `sftp:${ev.siteID}`;
      const siteName = sitesRef.current.find((s) => s.id === ev.siteID)?.name || ev.siteID;
      const msg = uiRef.current.t('siteDisconnectedBanner', { site: siteName });
      for (const side of ['left', 'right'] as const) {
        const list = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
        for (const tab of list) {
          if (tab.endpointId === endpointId) {
            updateTab(side, tab.id, (cur) => ({
              ...cur,
              loading: false,
              error: cur.error || msg,
            }));
          }
        }
      }
    });

    const unsubReconn = api.onSiteReconnected((ev) => {
      const siteName = sitesRef.current.find((s) => s.id === ev.siteID)?.name || ev.siteID;
      showToast(
        ev.resumed > 0
          ? uiRef.current.t('toastReconnectedResumed', { site: siteName, count: ev.resumed })
          : uiRef.current.t('toastReconnected', { site: siteName }),
      );
      void transferStore.refresh();
      const endpointId = `sftp:${ev.siteID}`;
      for (const side of ['left', 'right'] as const) {
        const list = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
        for (const tab of list) {
          if (tab.endpointId === endpointId && (tab.error || (tab.loading && tab.entries.length === 0))) {
            void loadDirectory(side, tab.id, tab.endpointId, tab.path, false);
          }
        }
      }
    });

    // When OS network returns after sleep or Wi-Fi/VPN drop, automatically recover errored remote tabs.
    const onOnline = () => {
      for (const side of ['left', 'right'] as const) {
        const list = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
        for (const tab of list) {
          if (tab.endpointId.startsWith('sftp:') && tab.error && !tab.loading) {
            void loadDirectory(side, tab.id, tab.endpointId, tab.path, false);
          }
        }
      }
    };
    let lastFocusRefreshAt = 0;
    const onWindowFocus = () => {
      const now = Date.now();
      if (now - lastFocusRefreshAt < 1000) return;
      lastFocusRefreshAt = now;
      void transferStore.refresh();
    };
    window.addEventListener('online', onOnline);
    window.addEventListener('focus', onWindowFocus);

    return () => {
      mounted = false;
      unsub();
      unsubSync();
      unsubEdit();
      unsubDisconn();
      unsubReconn();
      window.removeEventListener('online', onOnline);
      window.removeEventListener('focus', onWindowFocus);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const reconnectTabInSide = useCallback(
    async (side: 'left' | 'right', tab: PaneTab) => {
      const siteId = tab.siteId || (tab.endpointId.startsWith('sftp:') ? tab.endpointId.slice(5) : '');
      if (!siteId) {
        void loadDirectory(side, tab.id, tab.endpointId, tab.path, false);
        return;
      }
      const translate = uiRef.current.t;
      const site = sitesRef.current.find((s) => s.id === siteId);
      updateTab(side, tab.id, (cur) => ({ ...cur, loading: true }));
      showToast(translate('toastReconnecting', { name: site?.name || tab.title }));
      try {
        const res = await api.reconnectSite(siteId);
        if (res.hostKeyPrompt && site) {
          updateTab(side, tab.id, (cur) => ({ ...cur, loading: false }));
          setHostKeyPrompt({ error: res.hostKeyPrompt, site, side, reconnectTab: tab });
          return;
        }
        if (!res.connected) {
          const errMsg = res.error || 'unknown error';
          updateTab(side, tab.id, (cur) => ({ ...cur, loading: false, error: errMsg }));
          showToast(translate('toastConnectFailed', { err: errMsg }));
          return;
        }
        void loadDirectory(side, tab.id, tab.endpointId, tab.path, false);
      } catch (err) {
        const errMsg = String(err);
        updateTab(side, tab.id, (cur) => ({ ...cur, loading: false, error: errMsg }));
        showToast(translate('toastConnectFailed', { err: errMsg }));
      }
    },
    [loadDirectory, showToast, updateTab],
  );

  const connectSiteInSide = useCallback(
    async (site: Site, side: 'left' | 'right') => {
      const translate = uiRef.current.t;
      showToast(translate('toastConnecting', { name: site.name, host: site.host }));
      try {
        const res = await api.connectSite(site.id, '');
        if (res.hostKeyPrompt) {
          setHostKeyPrompt({ error: res.hostKeyPrompt, site, side });
          return;
        }
        if (!res.connected || !res.endpointId) {
          showToast(translate('toastConnectFailed', { err: res.error || 'unknown error' }));
          return;
        }
        const initDir = res.initialDir || '/';
        const newTab: PaneTab = {
          id: `tab-${tabCounter++}`,
          title: site.name,
          endpointId: res.endpointId,
          siteId: site.id,
          path: initDir,
          history: [initDir],
          historyIndex: 0,
          entries: [],
          loading: true,
          showHidden: false,
          filter: '',
          sortBy: 'name',
          sortAsc: true,
          selectedPaths: [],
          focusedIndex: -1,
        };
        if (side === 'left') {
          setLeftTabs((prev) => [...prev, newTab]);
          setLeftActiveId(newTab.id);
        } else {
          setRightTabs((prev) => [...prev, newTab]);
          setRightActiveId(newTab.id);
        }
        const capNote = res.execSupported
          ? translate('toastConnectedExec', { tool: res.remoteHashCmd || 'none' })
          : translate('toastConnectedSftpOnly');
        showToast(translate('toastConnected', { name: site.name }) + capNote);
        void loadDirectory(side, newTab.id, newTab.endpointId, newTab.path, false);
      } catch (err) {
        showToast(translate('toastConnectFailed', { err: String(err) }));
      }
    },
    [loadDirectory, showToast],
  );

  const handleTransferPaths = useCallback(
    async (srcEndpoint: string, paths: string[], dstEndpoint: string, dstDir: string, kind: TaskKind, snapshotDownload = false) => {
      setPredictedDrop(null);
      const { conflictPolicy, preferSnapshotDownload, serverToServer } = uiRef.current;
      for (const p of paths) {
        try {
          const task = await api.enqueueTransfer({
            kind,
            srcEndpoint,
            dstEndpoint,
            srcPath: p,
            dstDir,
            conflictPolicy,
            snapshotDownload,
            preferSnapshotDownload,
            serverToServer,
          });
          transferStore.prepend(task);
        } catch (err) {
          showToast(uiRef.current.t('toastEnqueueFailed', { err: String(err) }));
        }
      }
    },
    [showToast],
  );

  const copyEntries = useCallback((tab: PaneTab, entries: Entry[]) => {
    if (!entries.length) return;
    setFileClipboard({ endpointId: tab.endpointId, paths: entries.map((entry) => entry.path) });
    showToast(uiRef.current.t('toastFilesCopied', { count: entries.length }));
  }, [showToast]);

  const pasteEntries = useCallback((tab: PaneTab, targetDir: string) => {
    if (fileClipboard?.endpointId === tab.endpointId) {
      void handleTransferPaths(fileClipboard.endpointId, fileClipboard.paths, tab.endpointId, targetDir, 'copy');
    }
  }, [fileClipboard, handleTransferPaths]);

  const handleDownloadSnapshot = useCallback(async (tab: PaneTab, entries: Entry[], oppositeTab?: PaneTab) => {
    try {
      const destination = oppositeTab?.endpointId === 'local'
        ? oppositeTab.path
        : await api.chooseSnapshotDirectory(uiRef.current.t('ctxSnapshotDestination'));
      if (destination) {
        await handleTransferPaths(tab.endpointId, entries.map((entry) => entry.path), 'local', destination, 'copy', true);
      }
    } catch (err) {
      showToast(uiRef.current.t('toastEnqueueFailed', { err: String(err) }));
    }
  }, [handleTransferPaths, showToast]);

  const launchFileEditor = useCallback(
    async (tab: PaneTab, entry: Entry, command: string) => {
      if (entry.isDir) return;
      const translate = uiRef.current.t;
      const isRemote = tab.endpointId !== 'local';
      const editKey = `${tab.endpointId}\0${entry.path}`;
      if (isRemote) {
        if (openingEditKeysRef.current.has(editKey)) {
          showToast(translate('toastEditDownloading', { name: entry.name }), 0);
          return;
        }
        openingEditKeysRef.current.add(editKey);
        showToast(translate('toastEditDownloading', { name: entry.name }), 0);
      }
      try {
        await api.openRemoteEdit(tab.endpointId, entry.path, command);
        await refreshEditSessions();
        showToast(
          isRemote
            ? translate('toastEditOpenedRemote', { name: entry.name })
            : translate('toastEditOpenedLocal', { name: entry.name }),
        );
      } catch (err) {
        showToast(translate('toastEditFailed', { err: String(err) }));
      } finally {
        if (isRemote) {
          openingEditKeysRef.current.delete(editKey);
        }
      }
    },
    [refreshEditSessions, showToast],
  );

  const handleEditFile = useCallback(
    async (tab: PaneTab, entry: Entry) => {
      if (entry.isDir) return;
      const noExt = !hasFileExtension(entry.name);
      if (noExt) {
        const remembered = uiRef.current.noExtEditorCmd.trim();
        if (!remembered) {
          setOpenWithModal({ tab, entry, isNoExtension: true });
          return;
        }
        await launchFileEditor(tab, entry, remembered);
        return;
      }
      await launchFileEditor(tab, entry, uiRef.current.editorCmd);
    },
    [launchFileEditor],
  );

  const handleOpenWith = useCallback((tab: PaneTab, entry: Entry) => {
    if (entry.isDir) return;
    setOpenWithModal({ tab, entry, isNoExtension: !hasFileExtension(entry.name) });
  }, []);

  const handleCopyPath = useCallback(
    async (fullPath: string) => {
      try {
        await api.copyText(fullPath);
        showToast(uiRef.current.t('toastPathCopied', { path: fullPath }));
      } catch {
        showToast(fullPath);
      }
    },
    [showToast],
  );

  const handleExtractArchive = useCallback(
    async (tab: PaneTab, entry: Entry, intoSubdir: boolean) => {
      const translate = uiRef.current.t;
      showToast(translate('toastExtracting', { name: entry.name }), 0);
      try {
        await api.extractArchive(tab.endpointId, entry.path, intoSubdir);
        showToast(translate('toastExtracted', { name: entry.name }));
        const allSides: Array<['left' | 'right', PaneTab[]]> = [
          ['left', tabsRef.current.leftTabs],
          ['right', tabsRef.current.rightTabs],
        ];
        for (const [s, list] of allSides) {
          for (const other of list) {
            if (other.endpointId === tab.endpointId && other.path === tab.path) {
              void loadDirectory(s, other.id, other.endpointId, other.path, false);
            }
          }
        }
      } catch (err) {
        showToast(translate('toastExtractFailed', { err: String(err) }));
      }
    },
    [loadDirectory, showToast],
  );

  const handleCompressConfirm = useCallback(
    async (tab: PaneTab, entries: Entry[], archiveName: string, format: ArchiveFormat) => {
      const translate = uiRef.current.t;
      showToast(translate('toastCompressing', { name: archiveName }), 0);
      try {
        await api.compressEntries(
          tab.endpointId,
          tab.path,
          entries.map((e) => e.name),
          archiveName,
          format,
        );
        showToast(translate('toastCompressed', { name: archiveName }));
        const allSides: Array<['left' | 'right', PaneTab[]]> = [
          ['left', tabsRef.current.leftTabs],
          ['right', tabsRef.current.rightTabs],
        ];
        for (const [s, list] of allSides) {
          for (const other of list) {
            if (other.endpointId === tab.endpointId && other.path === tab.path) {
              void loadDirectory(s, other.id, other.endpointId, other.path, false);
            }
          }
        }
      } catch (err) {
        showToast(translate('toastCompressFailed', { err: String(err) }));
      }
    },
    [loadDirectory, showToast],
  );

  const handleSortChange = useCallback(
    (side: 'left' | 'right', tabId: string, sortBy: SortKey) => {
      updateTab(side, tabId, (cur) => ({
        ...cur,
        sortBy,
        sortAsc: cur.sortBy === sortBy ? !cur.sortAsc : true,
      }));
    },
    [updateTab],
  );

  const predictRouteOnDrag = useCallback(
    async (srcEndpoint: string, dstSide: 'left' | 'right', entries: Entry[]) => {
      const dstTab = getActiveTab(dstSide);
      if (!dstTab) return;
      const isLatest = uiRequests.start('route:' + dstSide);
      if (srcEndpoint !== dstTab.endpointId && srcEndpoint.startsWith('sftp:') && dstTab.endpointId.startsWith('sftp:')) {
        const { disabled, minBytes } = uiRef.current.serverToServer;
        if (disabled || (minBytes > 0 && entries.every((entry) => entry.isDir || entry.size <= minBytes))) {
          const unknownDirectorySize = !disabled && entries.some((entry) => entry.isDir);
          setPredictedDrop(unknownDirectorySize ? null : { side: dstSide, route: 'relay' });
          return;
        }
      }
      try {
        const dec = await api.predictTransferRoute(srcEndpoint, dstTab.endpointId);
        if (isLatest()) setPredictedDrop({ side: dstSide, route: dec.routeMode });
      } catch {
        if (isLatest()) setPredictedDrop(null);
      }
    },
    [getActiveTab, uiRequests],
  );

  const handleMoveTab = useCallback(
    (fromSide: 'left' | 'right', tabId: string, toSide: 'left' | 'right', targetIndex: number) => {
      const snapshot = tabsRef.current;
      const movedTab = (fromSide === 'left' ? snapshot.leftTabs : snapshot.rightTabs).find((t) => t.id === tabId);
      const res = moveTabBetweenPanes(
        snapshot,
        fromSide,
        tabId,
        toSide,
        targetIndex,
        () => makeLocalTab(uiRef.current.homeDir),
      );
      if (!res.changed) return;

      setLeftTabs(res.leftTabs);
      setRightTabs(res.rightTabs);
      setLeftActiveId(res.leftActiveId);
      setRightActiveId(res.rightActiveId);
      setActiveSide(toSide);

      if (res.spawnedFallback) {
        const { side, tab: fb } = res.spawnedFallback;
        void loadDirectory(side, fb.id, 'local', fb.path, false);
      }
      // If a tab was mid-loading when moved across panes, re-dispatch loadDirectory
      // against its new pane so its result updates the destination tab list.
      if (fromSide !== toSide && movedTab?.loading) {
        directoryRequests.invalidate(movedTab.id);
        void loadDirectory(toSide, movedTab.id, movedTab.endpointId, movedTab.path, false);
      }
    },
    [directoryRequests, loadDirectory],
  );

  const handleCloseTab = useCallback(
    (side: 'left' | 'right', tabId: string) => {
      const { leftTabs: lt, rightTabs: rt, leftActiveId: la, rightActiveId: ra } = tabsRef.current;
      const list = side === 'left' ? lt : rt;
      if (list.length <= 1) return;
      directoryRequests.invalidate(tabId);
      const index = list.findIndex((x) => x.id === tabId);
      const next = list.filter((x) => x.id !== tabId);
      const activeId = side === 'left' ? la : ra;
      // Activating a closed tab falls back to its neighbour instead of the first tab.
      const nextActiveId = activeId === tabId ? next[Math.min(index, next.length - 1)].id : activeId;
      if (side === 'left') {
        setLeftTabs(next);
        setLeftActiveId(nextActiveId);
      } else {
        setRightTabs(next);
        setRightActiveId(nextActiveId);
      }
    },
    [directoryRequests],
  );

  const handleNewLocalTab = useCallback(
    (side: 'left' | 'right') => {
      const home = uiRef.current.homeDir;
      const nt = makeLocalTab(home);
      if (side === 'left') {
        setLeftTabs((prev) => [...prev, nt]);
        setLeftActiveId(nt.id);
      } else {
        setRightTabs((prev) => [...prev, nt]);
        setRightActiveId(nt.id);
      }
      void loadDirectory(side, nt.id, 'local', home, false);
    },
    [loadDirectory],
  );

  const makePaneHandlers = useCallback(
    (side: 'left' | 'right'): PaneHandlers => {
      const opposite: 'left' | 'right' = side === 'left' ? 'right' : 'left';
      return {
        onFocusPane: () => setActiveSide(side),
        onSelectTab: (tabId) => (side === 'left' ? setLeftActiveId : setRightActiveId)(tabId),
        onCloseTab: (tabId) => handleCloseTab(side, tabId),
        onMoveTab: handleMoveTab,
        onNewLocalTab: () => handleNewLocalTab(side),
        onOpenConnectMenu: () => {
          setActiveSide(side);
          setShowPalette(true);
        },
        onNavigate: (tabId, newPath) => void navigateWithSync(side, tabId, newPath),
        onHistoryBack: (tabId) => handleHistoryMove(side, tabId, -1),
        onHistoryForward: (tabId) => handleHistoryMove(side, tabId, 1),
        onRefresh: (tabId) => {
          const list = side === 'left' ? tabsRef.current.leftTabs : tabsRef.current.rightTabs;
          const cur = list.find((x) => x.id === tabId);
          if (!cur) return;
          if (cur.endpointId.startsWith('sftp:') && (cur.error || cur.loading)) {
            void reconnectTabInSide(side, cur);
          } else {
            void loadDirectory(side, tabId, cur.endpointId, cur.path, false);
          }
        },
        onReconnectTab: (tab) => void reconnectTabInSide(side, tab),
        onToggleHidden: (tabId) => updateTab(side, tabId, (cur) => ({ ...cur, showHidden: !cur.showHidden })),
        onFilterChange: (tabId, filter) => updateTab(side, tabId, (cur) => ({ ...cur, filter })),
        onSortChange: (tabId, sortBy) => handleSortChange(side, tabId, sortBy),
        onSelectionChange: (tabId, selectedPaths, focusedIndex) =>
          updateTab(side, tabId, (cur) => ({ ...cur, selectedPaths, focusedIndex })),
        onMkdir: (tab) => setMkdirModal({ side, tab }),
        onCreateFile: (tab) => setNewFileModal({ side, tab }),
        onRename: (tab, entry) => setRenameModal({ side, tab, entry }),
        onLiveView: (tab, entry) => setLiveViewModal({ tab, entry }),
        onEditFile: (tab, entry) => void handleEditFile(tab, entry),
        onOpenWith: (tab, entry) => handleOpenWith(tab, entry),
        onCopyPath: (fullPath) => void handleCopyPath(fullPath),
        onCopyEntries: copyEntries,
        onPasteEntries: pasteEntries,
        onRemove: (tab, entries) => setDeleteModal({ side, tab, entries }),
        onCompress: (tab, entries) => setCompressModal({ side, tab, entries }),
        onExtract: (tab, entry, intoSubdir) => void handleExtractArchive(tab, entry, intoSubdir),
        onDownloadSnapshot: (tab, entries) => void handleDownloadSnapshot(tab, entries, getActiveTab(opposite)),
        onTransferToOpposite: (tab, entries, kind) => {
          const dst = getActiveTab(opposite);
          if (dst) {
            void handleTransferPaths(
              tab.endpointId,
              entries.map((e) => e.path),
              dst.endpointId,
              dst.path,
              kind,
            );
          }
        },
        onDropCopy: (payload: DragPayload, dstTab: PaneTab, targetDir: string) =>
          void handleTransferPaths(payload.endpointId, payload.paths, dstTab.endpointId, targetDir, 'copy'),
        onDragStartCrossPane: (srcEp, entries) => void predictRouteOnDrag(srcEp, opposite, entries),
        onDragEndCrossPane: () => {
          uiRequests.invalidate('route:' + opposite);
          setPredictedDrop(null);
        },
      };
    },
    [
      copyEntries,
      getActiveTab,
      handleCloseTab,
      handleCopyPath,
      handleDownloadSnapshot,
      handleEditFile,
      handleExtractArchive,
      handleHistoryMove,
      handleNewLocalTab,
      handleOpenWith,
      handleSortChange,
      handleMoveTab,
      handleTransferPaths,
      loadDirectory,
      navigateWithSync,
      pasteEntries,
      predictRouteOnDrag,
      reconnectTabInSide,
      uiRequests,
      updateTab,
    ],
  );

  const leftHandlers = useMemo(() => makePaneHandlers('left'), [makePaneHandlers]);
  const rightHandlers = useMemo(() => makePaneHandlers('right'), [makePaneHandlers]);

  const taskActions = useMemo<TaskActions>(
    () => ({
      onPause: (id) => void runTaskAction(() => api.pauseTask(id)),
      onResume: (id) => void runTaskAction(() => api.resumeTask(id)),
      onDownloadSnapshot: (task) => void handleTransferPaths(
        task.srcEndpoint, [task.srcPath], 'local', parentDir(task.dstPath), 'copy', true,
      ),
      onCancel: (id) => void runTaskAction(() => api.cancelTask(id)),
      onDelete: (id) => void runTaskAction(() => api.deleteTask(id)),
      onClearFinished: () => void runTaskAction(() => api.clearFinishedTasks()),
    }),
    [handleTransferPaths, runTaskAction],
  );

  // Global keyboard shortcuts tailored for Xftp / niri workflows.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const tag = (e.target as HTMLElement)?.tagName;
      const inInput = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
      const key = e.key.toLowerCase();
      const clipboardShortcut = (e.ctrlKey || e.metaKey) && (key === 'c' || key === 'v');
      const selectionTransfer = e.target instanceof HTMLInputElement && e.target.type === 'checkbox' &&
        (e.key === 'F5' || e.key === 'F6' || clipboardShortcut);

      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setShowPalette((v) => !v);
        return;
      }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'd') {
        e.preventDefault();
        setShowSyncDiff((v) => !v);
        return;
      }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'l') {
        e.preventDefault();
        setFocusPathSignal((n) => n + 1);
        return;
      }

      const inFloatingWindow =
        (e.target instanceof HTMLElement && !!e.target.closest('[data-floating-window]')) ||
        (document.activeElement instanceof HTMLElement &&
          !!document.activeElement.closest('[data-floating-window]'));

      const selectionInFloatingWindow = (() => {
        const sel = window.getSelection();
        if (!sel || sel.isCollapsed) return false;
        const anchor = sel.anchorNode instanceof HTMLElement ? sel.anchorNode : sel.anchorNode?.parentElement;
        return !!anchor?.closest('[data-floating-window]');
      })();

      const anyModalOpen =
        showSiteManager ||
        showPalette ||
        showSyncDiff ||
        showSettings ||
        !!hostKeyPrompt ||
        !!vaultPrompt ||
        !!mkdirModal ||
        !!newFileModal ||
        !!renameModal ||
        !!deleteModal ||
        !!compressModal ||
        !!openWithModal;

      if ((inInput && !selectionTransfer) || inFloatingWindow || selectionInFloatingWindow || anyModalOpen) {
        return;
      }

      const curTab = getActiveTab(activeSide);
      const oppSide: 'left' | 'right' = activeSide === 'left' ? 'right' : 'left';
      const oppTab = getActiveTab(oppSide);
      if (!curTab) return;

      if (e.altKey && e.key === 'ArrowLeft') {
        e.preventDefault();
        handleHistoryMove(activeSide, curTab.id, -1);
        return;
      }
      if (e.altKey && e.key === 'ArrowRight') {
        e.preventDefault();
        handleHistoryMove(activeSide, curTab.id, 1);
        return;
      }

      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'r') {
        e.preventDefault();
        void loadDirectory(activeSide, curTab.id, curTab.endpointId, curTab.path, false);
        return;
      }

      // Sorting/filtering the whole listing is only needed for selection-aware keys.
      let visible: Entry[] | null = null;
      const getVisible = () => (visible ??= getVisibleSortedEntries(curTab));

      if (clipboardShortcut && key === 'c' && window.getSelection()?.isCollapsed !== false) {
        const selection = new Set(curTab.selectedPaths);
        const entries = getVisible().filter((entry) => selection.has(entry.path));
        if (entries.length) {
          e.preventDefault();
          copyEntries(curTab, entries);
        }
        return;
      }
      if (clipboardShortcut && key === 'v' && fileClipboard?.endpointId === curTab.endpointId) {
        e.preventDefault();
        if (!e.repeat) pasteEntries(curTab, curTab.path);
        return;
      }

      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'a') {
        e.preventDefault();
        const list = getVisible();
        updateTab(activeSide, curTab.id, (cur) => ({
          ...cur,
          selectedPaths: list.map((x) => x.path),
          focusedIndex: list.length > 0 ? 0 : -1,
        }));
        return;
      }

      const moveFocus = (delta: number) => {
        const list = getVisible();
        if (list.length === 0) return;
        const nextIdx =
          curTab.focusedIndex < 0 ? 0 : Math.max(0, Math.min(list.length - 1, curTab.focusedIndex + delta));
        updateTab(activeSide, curTab.id, (cur) => ({
          ...cur,
          focusedIndex: nextIdx,
          selectedPaths: [list[nextIdx].path],
        }));
      };

      const selectIndex = (index: number) => {
        const list = getVisible();
        if (list.length === 0) return;
        updateTab(activeSide, curTab.id, (cur) => ({
          ...cur,
          focusedIndex: index,
          selectedPaths: [list[index].path],
        }));
      };

      if (e.key === 'Tab') {
        e.preventDefault();
        setActiveSide(oppSide);
      } else if (e.key === '/') {
        e.preventDefault();
        setFocusFilterSignal((n) => n + 1);
      } else if (e.key === 'ArrowDown' || (vimMode && e.key === 'j')) {
        e.preventDefault();
        moveFocus(1);
      } else if (e.key === 'ArrowUp' || (vimMode && e.key === 'k')) {
        e.preventDefault();
        moveFocus(-1);
      } else if (e.key === 'PageDown' || e.key === 'PageUp') {
        e.preventDefault();
        const page = Math.max(1, Math.floor((window.innerHeight - 220) / rowHeight));
        moveFocus(e.key === 'PageDown' ? page : -page);
      } else if (e.key === 'Home') {
        e.preventDefault();
        selectIndex(0);
      } else if (e.key === 'End' || (vimMode && e.key === 'G')) {
        e.preventDefault();
        selectIndex(getVisible().length - 1);
      } else if (e.key === 'Enter' || (vimMode && e.key === 'l')) {
        const list = getVisible();
        const target = curTab.focusedIndex >= 0 ? list[curTab.focusedIndex] : undefined;
        if (target?.isDir) {
          e.preventDefault();
          void navigateWithSync(activeSide, curTab.id, target.path);
        }
      } else if (e.key === 'Backspace' || (vimMode && e.key === 'h')) {
        e.preventDefault();
        void navigateWithSync(activeSide, curTab.id, parentDir(curTab.path));
      } else if (e.key === 'F4' && curTab.selectedPaths.length === 1) {
        e.preventDefault();
        const ent = curTab.entries.find((x) => x.path === curTab.selectedPaths[0]);
        if (ent && !ent.isDir) void handleEditFile(curTab, ent);
      } else if ((e.key === 'F5' || e.key === 'F6') && oppTab && curTab.selectedPaths.length > 0) {
        e.preventDefault();
        const selection = new Set(curTab.selectedPaths);
        const paths = getVisible().filter((entry) => selection.has(entry.path)).map((entry) => entry.path);
        if (paths.length > 0) {
          void handleTransferPaths(curTab.endpointId, paths, oppTab.endpointId, oppTab.path, e.key === 'F5' ? 'copy' : 'move');
        }
      } else if (e.key === 'F7') {
        e.preventDefault();
        setMkdirModal({ side: activeSide, tab: curTab });
      } else if (e.key === 'F2' && curTab.selectedPaths.length === 1) {
        e.preventDefault();
        const ent = curTab.entries.find((x) => x.path === curTab.selectedPaths[0]);
        if (ent) setRenameModal({ side: activeSide, tab: curTab, entry: ent });
      } else if (e.key === 'Delete' && curTab.selectedPaths.length > 0) {
        e.preventDefault();
        const ents = curTab.entries.filter((x) => curTab.selectedPaths.includes(x.path));
        if (ents.length > 0) setDeleteModal({ side: activeSide, tab: curTab, entries: ents });
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [
    activeSide,
    compressModal,
    copyEntries,
    fileClipboard,
    deleteModal,
    getActiveTab,
    handleEditFile,
    handleHistoryMove,
    handleTransferPaths,
    hostKeyPrompt,
    loadDirectory,
    mkdirModal,
    navigateWithSync,
    pasteEntries,
    newFileModal,
    openWithModal,
    renameModal,
    rowHeight,
    showPalette,
    showSettings,
    showSiteManager,
    showSyncDiff,
    updateTab,
    vaultPrompt,
    vimMode,
  ]);

  const handleDragDivider = (e: React.MouseEvent) => {
    e.preventDefault();
    const startX = e.clientX;
    const startPct = splitPct;
    const parent = e.currentTarget.parentElement;
    const totalW = parent?.clientWidth || window.innerWidth;
    const onMove = (ev: MouseEvent) => {
      const deltaPct = ((ev.clientX - startX) / totalW) * 100;
      setSplitPct(Math.max(25, Math.min(75, startPct + deltaPct)));
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  const connectedSiteIds = useMemo(() => {
    const ids = new Set<string>();
    for (const tab of [...leftTabs, ...rightTabs]) {
      if (tab.siteId) ids.add(tab.siteId);
      else if (tab.endpointId.startsWith('sftp:')) ids.add(tab.endpointId.slice(5));
    }
    return ids;
  }, [leftTabs, rightTabs]);

  const activeTabForSidebar = getActiveTab(activeSide);
  const activeLocalPath =
    activeTabForSidebar?.endpointId === 'local' ? activeTabForSidebar.path : undefined;

  const handleOpenLocalPath = useCallback(
    (targetPath: string) => {
      const cur = getActiveTab(activeSide);
      if (cur && cur.endpointId === 'local') {
        void navigateWithSync(activeSide, cur.id, targetPath);
        return;
      }
      const nt = makeLocalTab(targetPath);
      if (activeSide === 'left') {
        setLeftTabs((prev) => [...prev, nt]);
        setLeftActiveId(nt.id);
      } else {
        setRightTabs((prev) => [...prev, nt]);
        setRightActiveId(nt.id);
      }
      void loadDirectory(activeSide, nt.id, 'local', targetPath, false);
    },
    [activeSide, getActiveTab, loadDirectory, navigateWithSync],
  );

  const handleAddLocalBookmark = useCallback((path: string) => {
    setLocalBookmarks((prev) => (prev.includes(path) ? prev : [...prev, path]));
  }, []);

  const handleRemoveLocalBookmark = useCallback((path: string) => {
    setLocalBookmarks((prev) => prev.filter((p) => p !== path));
  }, []);

  // Go <-> React Workspace Bridge (Phase 3): push revisioned snapshots, report focus,
  // and execute serialized Agent UI commands with idempotent acks.
  const wsRevisionRef = useRef(0);
  const wsDeduperRef = useRef<WorkspaceCommandDeduper | null>(null);
  if (wsDeduperRef.current === null) {
    wsDeduperRef.current = new WorkspaceCommandDeduper();
  }
  const latestWorkspaceSnapshotRef = useRef(
    buildWorkspaceSnapshot({
      revision: 0,
      activeSide,
      leftActiveId,
      rightActiveId,
      leftTabs,
      rightTabs,
      liveView: liveViewModal,
    }),
  );

  useEffect(() => {
    wsRevisionRef.current += 1;
    const snap = buildWorkspaceSnapshot({
      revision: wsRevisionRef.current,
      activeSide,
      leftActiveId,
      rightActiveId,
      leftTabs,
      rightTabs,
      liveView: liveViewModal,
    });
    latestWorkspaceSnapshotRef.current = snap;
    void api.updateWorkspaceSnapshot(snap);
  }, [activeSide, leftActiveId, rightActiveId, leftTabs, rightTabs, liveViewModal]);

  useEffect(() => {
    void api.reportWindowFocus();
    const onFocus = () => void api.reportWindowFocus();
    window.addEventListener('focus', onFocus);
    return () => window.removeEventListener('focus', onFocus);
  }, []);

  useEffect(() => {
    void api.getAgentStatus().then((st) => {
      setAgentStatus(st);
      if (st.pendingApprovals?.length) {
        setApprovalQueue(st.pendingApprovals);
      }
    }).catch(() => {});
    const offStatus = api.onAgentStatus((st) => {
      setAgentStatus(st);
      setApprovalQueue((prev) => {
        const liveIds = new Set((st.pendingApprovals ?? []).map((p) => p.id));
        const kept = prev.filter((p) => liveIds.has(p.id));
        for (const p of st.pendingApprovals ?? []) {
          if (!kept.some((x) => x.id === p.id)) kept.push(p);
        }
        return kept;
      });
    });
    const offApproval = api.onAgentApproval((prompt) => {
      setApprovalQueue((prev) => (prev.some((x) => x.id === prompt.id) ? prev : [...prev, prompt]));
    });
    return () => {
      offStatus();
      offApproval();
    };
  }, []);

  useEffect(() => {
    return api.onWorkspaceCommand((rawCmd) => {
      if (!isValidWorkspaceCommand(rawCmd)) return;
      const deduper = wsDeduperRef.current!;
      if (deduper.has(rawCmd.commandId)) {
        void api.ackWorkspaceCommand({
          commandId: rawCmd.commandId,
          ok: true,
          revision: latestWorkspaceSnapshotRef.current.revision,
          snapshot: latestWorkspaceSnapshotRef.current,
        });
        return;
      }
      deduper.mark(rawCmd.commandId);

      const fail = (errorCode: string, error: string) => {
        void api.ackWorkspaceCommand({
          commandId: rawCmd.commandId,
          ok: false,
          revision: latestWorkspaceSnapshotRef.current.revision,
          errorCode,
          error,
        });
      };

      const finish = (nextSnap: typeof latestWorkspaceSnapshotRef.current) => {
        latestWorkspaceSnapshotRef.current = nextSnap;
        void api.ackWorkspaceCommand({
          commandId: rawCmd.commandId,
          ok: true,
          revision: nextSnap.revision,
          snapshot: nextSnap,
        });
      };

      const side: 'left' | 'right' =
        rawCmd.side === 'left' || rawCmd.side === 'right' ? rawCmd.side : activeSide;
      const snapNow = tabsRef.current;
      const curList = side === 'left' ? snapNow.leftTabs : snapNow.rightTabs;
      const curActiveId = side === 'left' ? snapNow.leftActiveId : snapNow.rightActiveId;
      const targetTab =
        (rawCmd.tabId ? curList.find((x) => x.id === rawCmd.tabId) : undefined) ??
        curList.find((x) => x.id === curActiveId) ??
        curList[0];

      const makeNextSnap = (overrides?: Partial<{
        activeSide: 'left' | 'right';
        leftActiveId: string;
        rightActiveId: string;
        leftTabs: PaneTab[];
        rightTabs: PaneTab[];
        liveView: { tab: PaneTab; entry: Entry } | null;
      }>) => {
        wsRevisionRef.current += 1;
        return buildWorkspaceSnapshot({
          revision: wsRevisionRef.current,
          activeSide: overrides?.activeSide ?? activeSide,
          leftActiveId: overrides?.leftActiveId ?? snapNow.leftActiveId,
          rightActiveId: overrides?.rightActiveId ?? snapNow.rightActiveId,
          leftTabs: overrides?.leftTabs ?? snapNow.leftTabs,
          rightTabs: overrides?.rightTabs ?? snapNow.rightTabs,
          liveView: overrides && 'liveView' in overrides ? (overrides.liveView ?? null) : liveViewModal,
        });
      };

      switch (rawCmd.action) {
        case 'focus_pane': {
          setActiveSide(side);
          finish(makeNextSnap({ activeSide: side }));
          return;
        }
        case 'navigate_pane': {
          if (!targetTab || !rawCmd.path) {
            fail('invalid_request', 'navigate_pane requires an active tab and path');
            return;
          }
          setActiveSide(side);
          void navigateWithSync(side, targetTab.id, rawCmd.path);
          const updatedList = curList.map((x) =>
            x.id === targetTab.id ? { ...x, path: rawCmd.path! } : x,
          );
          finish(
            makeNextSnap({
              activeSide: side,
              leftTabs: side === 'left' ? updatedList : snapNow.leftTabs,
              rightTabs: side === 'right' ? updatedList : snapNow.rightTabs,
            }),
          );
          return;
        }
        case 'open_tab': {
          setActiveSide(side);
          if (rawCmd.siteId || (rawCmd.endpointId && rawCmd.endpointId.startsWith('sftp:'))) {
            const siteId = rawCmd.siteId || rawCmd.endpointId!.slice(5);
            const site = sitesRef.current.find((s) => s.id === siteId);
            if (!site) {
              fail('site_not_found', `site ${siteId} not found`);
              return;
            }
            const nextSite = rawCmd.path ? { ...site, defaultRemoteDir: rawCmd.path } : site;
            void connectSiteInSide(nextSite, side);
            finish(makeNextSnap({ activeSide: side }));
            return;
          }
          const targetPath = rawCmd.path || uiRef.current.homeDir || '/';
          const nt = makeLocalTab(targetPath);
          const nextList = [...curList, nt];
          if (side === 'left') {
            setLeftTabs(nextList);
            setLeftActiveId(nt.id);
          } else {
            setRightTabs(nextList);
            setRightActiveId(nt.id);
          }
          void loadDirectory(side, nt.id, 'local', targetPath, false);
          finish(
            makeNextSnap({
              activeSide: side,
              leftTabs: side === 'left' ? nextList : snapNow.leftTabs,
              rightTabs: side === 'right' ? nextList : snapNow.rightTabs,
              leftActiveId: side === 'left' ? nt.id : snapNow.leftActiveId,
              rightActiveId: side === 'right' ? nt.id : snapNow.rightActiveId,
            }),
          );
          return;
        }
        case 'close_tab': {
          if (!targetTab) {
            fail('invalid_request', 'no tab to close');
            return;
          }
          if (curList.length <= 1) {
            fail('cannot_close_last_tab', 'cannot close the last remaining tab in a pane');
            return;
          }
          handleCloseTab(side, targetTab.id);
          const idx = curList.findIndex((x) => x.id === targetTab.id);
          const nextList = curList.filter((x) => x.id !== targetTab.id);
          const nextActiveId =
            curActiveId === targetTab.id ? nextList[Math.min(idx, nextList.length - 1)].id : curActiveId;
          finish(
            makeNextSnap({
              leftTabs: side === 'left' ? nextList : snapNow.leftTabs,
              rightTabs: side === 'right' ? nextList : snapNow.rightTabs,
              leftActiveId: side === 'left' ? nextActiveId : snapNow.leftActiveId,
              rightActiveId: side === 'right' ? nextActiveId : snapNow.rightActiveId,
            }),
          );
          return;
        }
        case 'select_paths': {
          if (!targetTab) {
            fail('invalid_request', 'no active tab');
            return;
          }
          const paths = Array.isArray(rawCmd.paths) ? rawCmd.paths : [];
          updateTab(side, targetTab.id, (cur) => ({
            ...cur,
            selectedPaths: paths,
            focusedIndex: paths.length > 0 ? 0 : -1,
          }));
          const nextList = curList.map((x) =>
            x.id === targetTab.id ? { ...x, selectedPaths: paths } : x,
          );
          finish(
            makeNextSnap({
              leftTabs: side === 'left' ? nextList : snapNow.leftTabs,
              rightTabs: side === 'right' ? nextList : snapNow.rightTabs,
            }),
          );
          return;
        }
        case 'open_live_view': {
          if (!rawCmd.path) {
            fail('invalid_request', 'open_live_view requires path');
            return;
          }
          const epId = rawCmd.endpointId || targetTab?.endpointId || 'local';
          const matchedTab =
            [...snapNow.leftTabs, ...snapNow.rightTabs].find((x) => x.endpointId === epId) ??
            targetTab ??
            makeLocalTab(uiRef.current.homeDir);
          const syntheticTab: PaneTab =
            matchedTab.endpointId === epId
              ? matchedTab
              : {
                  ...matchedTab,
                  endpointId: epId,
                  title:
                    epId === 'local'
                      ? uiRef.current.t('localTabTitle')
                      : sitesRef.current.find((s) => `sftp:${s.id}` === epId)?.name ?? epId,
                };
          const cleaned = rawCmd.path.replace(/\/+$/, '');
          const baseName = cleaned.slice(cleaned.lastIndexOf('/') + 1) || cleaned;
          const existingEntry = syntheticTab.entries.find((e) => e.path === rawCmd.path);
          const liveEntry: Entry = existingEntry ?? {
            name: baseName,
            path: rawCmd.path,
            isDir: false,
            isSymlink: false,
            size: 0,
            mode: 0o644,
            modTimeUnix: 0,
          };
          const nextLive = { tab: syntheticTab, entry: liveEntry };
          setLiveViewModal(nextLive);
          finish(makeNextSnap({ liveView: nextLive }));
          return;
        }
        case 'close_live_view': {
          setLiveViewModal(null);
          finish(makeNextSnap({ liveView: null }));
          return;
        }
        default:
          fail('invalid_action', `unsupported workspace action: ${rawCmd.action}`);
      }
    });
  }, [activeSide, connectSiteInSide, handleCloseTab, liveViewModal, loadDirectory, navigateWithSync, updateTab]);

  const isLight = theme === 'light';

  return (
    <div className="h-screen w-screen flex flex-col bg-[var(--bg-canvas)] text-[var(--text-primary)] overflow-hidden">
      {/* Top Toolbar */}
      <header className="h-10 flex items-center justify-between gap-2 px-2.5 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)] shrink-0 select-none">
        <div className="flex items-center gap-1 min-w-0">
          <button
            type="button"
            onClick={() => setShowSitesSidebar((v) => !v)}
            aria-pressed={showSitesSidebar}
            className={`h-7 w-7 rounded-md flex items-center justify-center transition-colors shrink-0 ${
              showSitesSidebar
                ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)]'
                : 'text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
            }`}
            title={t('sidebarToggleTip')}
          >
            <PanelLeft className="w-3.5 h-3.5" />
          </button>

          <div className="flex items-center gap-1.5 font-semibold text-xs tracking-tight px-2 mr-1 border-r border-[var(--border-subtle)] shrink-0">
            <BrandLogo className="w-4 h-4 shrink-0" />
            <span>{t('appName')}</span>
          </div>

          <button
            onClick={() => setShowSiteManager(true)}
            className="h-7 px-2.5 text-xs leading-none rounded-md text-[var(--text-primary)] bg-[var(--bg-elevated)]/80 hover:bg-[var(--bg-elevated)] border border-[var(--border-subtle)] transition-colors inline-flex items-center gap-1.5 shrink-0"
          >
            <Server className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
            <span>{t('siteManager')}</span>
            <span className="h-4 min-w-4 px-1 text-[10px] leading-none font-mono tabular-nums rounded bg-[var(--bg-canvas)] text-[var(--text-muted)] inline-flex items-center justify-center">
              {sites.length}
            </span>
          </button>

          <button
            onClick={() => setShowPalette(true)}
            className="h-7 px-2.5 text-xs leading-none rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors inline-flex items-center gap-1.5 shrink-0"
            title={`${t('quickConnect')} (Ctrl+K)`}
          >
            <Command className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
            <span>{t('quickConnect')}</span>
          </button>

          <button
            onClick={() => setShowSyncDiff(true)}
            className="h-7 px-2.5 text-xs leading-none rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors inline-flex items-center gap-1.5 shrink-0"
            title={`${t('dirCompare')} (Ctrl+D)`}
          >
            <GitCompare className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
            <span>{t('dirCompare')}</span>
          </button>

          <button
            onClick={() => setSyncBrowsing((v) => !v)}
            className={`h-7 px-2.5 text-xs leading-none rounded-md border transition-colors inline-flex items-center gap-1.5 shrink-0 ${
              syncBrowsing
                ? 'bg-[var(--accent-soft)] border-[var(--accent-border)] text-[var(--accent-text)] font-medium'
                : 'border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
            }`}
            title={t('syncBrowsingTip')}
          >
            <Link className="w-3.5 h-3.5 shrink-0" />
            <span>{t('syncBrowsing')}</span>
          </button>
        </div>

        <div className="flex items-center gap-1 text-xs shrink-0">
          {(agentStatus.enabled || agentStatus.activeCalls > 0) && (
            <div className="h-7 flex items-center gap-1.5 px-2 rounded-md bg-[var(--bg-elevated)] border border-[var(--border-subtle)] text-[var(--text-secondary)] mr-1">
              <span
                className="w-1.5 h-1.5 rounded-full shrink-0"
                style={{
                  backgroundColor:
                    agentStatus.activeCalls > 0 ? 'var(--accent)' : 'var(--status-ok)',
                }}
              />
              <span className="text-[11px]">
                {agentStatus.lastClient ? `Agent · ${agentStatus.lastClient}` : 'Agent'}
              </span>
              <button
                type="button"
                onClick={() => {
                  void api.triggerAgentKillSwitch().then(() => {
                    showToast(t('agentKillDone'));
                  });
                }}
                className="pl-1.5 ml-0.5 border-l border-[var(--border-subtle)] text-[10.5px] text-[var(--text-muted)] hover:text-[var(--status-danger)]"
                title={t('agentKillDesc')}
              >
                {t('agentKillShort')}
              </button>
            </div>
          )}

          {editSessions.length > 0 && (
            <div className="h-7 flex items-center gap-1.5 px-2 rounded-md bg-[var(--bg-elevated)] border border-[var(--border-subtle)] text-[var(--text-secondary)] mr-1">
              <FileCode2 className="w-3.5 h-3.5 text-[var(--text-muted)]" />
              <span>
                {t('watchingEdits')} {editSessions.length}
              </span>
              <button
                onClick={async () => {
                  for (const s of editSessions) {
                    await api.stopEditSession(s.id);
                  }
                  setEditSessions([]);
                }}
                className="text-[var(--text-muted)] hover:text-[var(--status-danger)] ml-0.5"
                title={t('stopAllEditsTip')}
              >
                <X className="w-3 h-3" />
              </button>
            </div>
          )}

          {vaultPrompt && (
            <button
              onClick={() => setVaultPrompt({ hasFile: vaultPrompt.hasFile })}
              className="h-7 px-2 rounded-md bg-[var(--bg-elevated)] border border-[var(--border-subtle)] text-[var(--status-warn)] hover:opacity-90 transition-colors flex items-center gap-1.5 mr-1"
            >
              <KeyRound className="w-3.5 h-3.5" />
              <span>{t('unlockVaultBtn')}</span>
            </button>
          )}

          {vimMode && (
            <span
              className="h-6 px-1.5 rounded text-[10px] font-mono font-medium bg-[var(--bg-elevated)] text-[var(--text-muted)] flex items-center mr-0.5"
              title={t('vimModeTip')}
            >
              VIM
            </span>
          )}

          <button
            onClick={() => setTheme(isLight ? 'dark' : 'light')}
            className="h-7 w-7 rounded-md flex items-center justify-center text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors"
            title={isLight ? t('toggleDarkMode') : t('toggleLightMode')}
          >
            {isLight ? <Moon className="w-4 h-4" /> : <Sun className="w-4 h-4" />}
          </button>

          <button
            ref={settingsBtnRef}
            onClick={() => setShowSettings((v) => !v)}
            aria-expanded={showSettings}
            className={`h-7 px-2 rounded-md flex items-center gap-1.5 transition-colors ${
              showSettings
                ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)]'
                : 'text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
            }`}
            title={t('settingsTitle')}
          >
            <Settings className="w-3.5 h-3.5" />
            <span className="text-xs">{t('settingsBtn')}</span>
          </button>
        </div>
      </header>

      <SettingsPopover
        open={showSettings}
        appVersion={appVersion}
        sites={sites}
        onClose={() => setShowSettings(false)}
        anchorRef={settingsBtnRef}
        theme={theme}
        onChangeTheme={setTheme}
        reduceMotion={reduceMotion}
        onChangeReduceMotion={setReduceMotion}
        locale={locale}
        onChangeLocale={setLocale}
        conflictPolicy={conflictPolicy}
        onChangeConflictPolicy={setConflictPolicy}
        preferSnapshotDownload={preferSnapshotDownload}
        onChangePreferSnapshotDownload={setPreferSnapshotDownload}
        serverToServer={serverToServer}
        onChangeServerToServer={setServerToServer}
        fontSize={fontSize}
        onChangeFontSize={setFontSize}
        editorCmd={editorCmd}
        onChangeEditorCmd={setEditorCmd}
        noExtEditorCmd={noExtEditorCmd}
        onClearNoExtEditorCmd={() => setNoExtEditorCmd('')}
        detectedEditors={detectedEditors}
        vimMode={vimMode}
        onToggleVimMode={() => setVimMode((v) => !v)}
      />

      {/* Main Edge-to-Edge Dual Pane Workspace with Optional Collapsible Sites Sidebar */}
      <main className="flex flex-1 min-h-0 overflow-hidden">
        {showSitesSidebar && (
          <SitesSidebar
            sites={sites}
            connectedSiteIds={connectedSiteIds}
            homeDir={homeDir}
            localBookmarks={localBookmarks}
            activeLocalPath={activeLocalPath}
            onConnectSite={(s) => void connectSiteInSide(s, activeSide)}
            onOpenLocalPath={handleOpenLocalPath}
            onAddLocalBookmark={handleAddLocalBookmark}
            onRemoveLocalBookmark={handleRemoveLocalBookmark}
            onOpenSiteManager={() => setShowSiteManager(true)}
          />
        )}

        <div className="flex flex-1 min-w-0 min-h-0 overflow-hidden">
          <div style={{ width: `${splitPct}%` }} className="h-full min-w-0">
            <FilePane
              side="left"
              active={activeSide === 'left'}
              tabs={leftTabs}
              activeTabId={leftActiveId}
              clipboardEndpoint={fileClipboard?.endpointId}
              predictedDropRoute={predictedDrop?.side === 'left' ? predictedDrop.route : null}
              columnConfig={columnConfig}
              onChangeColumnConfig={setColumnConfig}
              fontSize={fontSize}
              rowHeight={rowHeight}
              handlers={leftHandlers}
              focusPathSignal={focusPathSignal}
              focusFilterSignal={focusFilterSignal}
            />
          </div>

          <div
            onMouseDown={handleDragDivider}
            className="relative w-px bg-[var(--border-subtle)] cursor-col-resize group shrink-0"
          >
            <span className="absolute inset-y-0 -left-[2px] w-[5px] group-hover:bg-[var(--accent)]/40 transition-colors" />
          </div>

          <div style={{ width: `${100 - splitPct}%` }} className="h-full min-w-0">
            <FilePane
              side="right"
              active={activeSide === 'right'}
              tabs={rightTabs}
              activeTabId={rightActiveId}
              clipboardEndpoint={fileClipboard?.endpointId}
              predictedDropRoute={predictedDrop?.side === 'right' ? predictedDrop.route : null}
              columnConfig={columnConfig}
              onChangeColumnConfig={setColumnConfig}
              fontSize={fontSize}
              rowHeight={rowHeight}
              handlers={rightHandlers}
              focusPathSignal={focusPathSignal}
              focusFilterSignal={focusFilterSignal}
            />
          </div>
        </div>
      </main>

      {/* Bottom Transfer Drawer */}
      <TransferDrawer actions={taskActions} preferSnapshotDownload={preferSnapshotDownload} />

      {/* Global Custom Themed Tooltip Layer */}
      <TooltipLayer />

      {/* Toast Notification */}
      <Presence variant="toast">
        {toast && (
          <div className="fixed bottom-12 right-4 px-3 py-1.5 rounded-lg bg-[var(--bg-popover)] border border-[var(--border-strong)] text-xs shadow-xl z-50">
            {toast}
          </div>
        )}
      </Presence>

      {/* Action & Feature Modals */}
      <Presence>
        {mkdirModal && (
          <InputDialog
            title={t('dlgMkdirTitle')}
            placeholder={t('dlgMkdirPlaceholder')}
            onCancel={() => setMkdirModal(null)}
            onConfirm={async (name) => {
              const { side, tab } = mkdirModal;
              if (!isSingleName(name)) {
                showToast(t('toastInvalidName'));
                return;
              }
              setMkdirModal(null);
              try {
                await api.makeDir(tab.endpointId, tab.path, name);
                refreshAfterFileOperation(side, tab);
              } catch (err) {
                showToast(t('toastMkdirFailed', { err: String(err) }));
              }
            }}
          />
        )}
      </Presence>

      <Presence>
        {newFileModal && (
          <InputDialog
            title={t('dlgNewFileTitle')}
            placeholder={t('dlgNewFilePlaceholder')}
            onCancel={() => setNewFileModal(null)}
            onConfirm={async (name) => {
              const { side, tab } = newFileModal;
              if (!isSingleName(name)) {
                showToast(t('toastInvalidName'));
                return;
              }
              setNewFileModal(null);
              try {
                await api.createFile(tab.endpointId, tab.path, name);
                refreshAfterFileOperation(side, tab);
              } catch (err) {
                showToast(t('toastCreateFileFailed', { err: String(err) }));
              }
            }}
          />
        )}
      </Presence>

      <Presence>
        {renameModal && (
          <InputDialog
            title={t('dlgRenameTitle')}
            placeholder={t('dlgRenamePlaceholder')}
            initialValue={renameModal.entry.name}
            selectStem={!renameModal.entry.isDir}
            onCancel={() => setRenameModal(null)}
            onConfirm={async (nextName) => {
              const { side, tab, entry } = renameModal;
              if (nextName === entry.name) return;
              if (!isSingleName(nextName)) {
                showToast(t('toastInvalidName'));
                return;
              }
              setRenameModal(null);
              try {
                await api.renamePath(tab.endpointId, entry.path, nextName);
                refreshAfterFileOperation(side, tab);
              } catch (err) {
                showToast(t('toastRenameFailed', { err: String(err) }));
              }
            }}
          />
        )}
      </Presence>

      <Presence>
        {deleteModal && (
          <ConfirmDeleteDialog
            names={deleteModal.entries.map((e) => e.name)}
            onCancel={() => setDeleteModal(null)}
            onConfirm={async () => {
              const { side, tab, entries } = deleteModal;
              setDeleteModal(null);
  
              const makeKey = (p: string) => `${tab.endpointId}\0${p}`;
              const pending = entries.filter((ent) => !deletingPathsRef.current.has(makeKey(ent.path)));
              const deletingMsg =
                entries.length === 1
                  ? t('toastDeleting', { name: entries[0].name })
                  : t('toastDeletingMulti', { count: entries.length });
  
              if (pending.length === 0) {
                showToast(deletingMsg);
                return;
              }
              for (const ent of pending) {
                deletingPathsRef.current.add(makeKey(ent.path));
              }
              // Keep an in-progress indicator visible while deletion runs (useful for huge remote directories).
              showToast(deletingMsg, 0);
  
              let hadError = false;
              try {
                const queue = [...pending];
                const workers = Math.min(6, queue.length);
                await Promise.all(
                  Array.from({ length: workers }, async () => {
                    while (queue.length > 0) {
                      const ent = queue.shift();
                      if (!ent) return;
                      try {
                        await api.removePath(tab.endpointId, ent.path, ent.isDir);
                      } catch (err) {
                        hadError = true;
                        showToast(t('toastDeleteFailed', { name: ent.name, err: String(err) }));
                      }
                    }
                  }),
                );
              } finally {
                for (const ent of pending) {
                  deletingPathsRef.current.delete(makeKey(ent.path));
                }
                if (!hadError) {
                  setToast((cur) => (cur === deletingMsg ? '' : cur));
                }
                refreshAfterFileOperation(side, tab);
                // Also refresh any other open tab showing the same remote/local directory.
                const allSides: Array<['left' | 'right', PaneTab[]]> = [
                  ['left', tabsRef.current.leftTabs],
                  ['right', tabsRef.current.rightTabs],
                ];
                for (const [s, list] of allSides) {
                  for (const other of list) {
                    if (
                      other.id !== tab.id &&
                      other.endpointId === tab.endpointId &&
                      other.path === tab.path
                    ) {
                      void loadDirectory(s, other.id, other.endpointId, other.path, false);
                    }
                  }
                }
              }
            }}
          />
        )}
      </Presence>

      <Presence>
        {compressModal && (
          <CompressDialog
            entries={compressModal.entries}
            currentDirName={compressModal.tab.path.replace(/\/+$/, '').split('/').pop() || ''}
            onCancel={() => setCompressModal(null)}
            onConfirm={(archiveName, format) => {
              const { tab, entries } = compressModal;
              if (!isSingleName(archiveName)) {
                showToast(t('toastInvalidName'));
                return;
              }
              setCompressModal(null);
              void handleCompressConfirm(tab, entries, archiveName, format);
            }}
          />
        )}
      </Presence>

      <Presence variant="window">
        {liveViewModal && (
          <LiveViewModal
            tab={liveViewModal.tab}
            entry={liveViewModal.entry}
            onClose={closeLiveView}
            onOpenInEditor={handleEditFile}
          />
        )}
      </Presence>

      <Presence>
        {showSiteManager && (
          <SiteManagerModal
            sites={sites}
            onClose={() => setShowSiteManager(false)}
            onSaveSite={async (site, secret) => {
              const saved = await api.saveSite(site, secret);
              setSites(await api.listSites());
              return saved;
            }}
            onDeleteSite={async (id) => {
              await api.deleteSite(id);
              setSites(await api.listSites());
            }}
            onImportSSHConfig={async () => {
              const imported = await api.importSSHConfig();
              setSites(await api.listSites());
              return imported.length;
            }}
            onConnectSite={(s) => void connectSiteInSide(s, activeSide)}
          />
        )}
      </Presence>

      <Presence>
        {showSyncDiff && getActiveTab('left') && getActiveTab('right') && (
          <SyncDiffModal
            leftTab={getActiveTab('left')!}
            rightTab={getActiveTab('right')!}
            preferSnapshotDownload={preferSnapshotDownload}
            serverToServer={serverToServer}
            onClose={() => setShowSyncDiff(false)}
            onSyncStarted={(count) => {
              showToast(t('toastSyncEnqueued', { count }));
              void transferStore.refresh();
            }}
          />
        )}
      </Presence>

      <Presence>
        {showPalette && (
          <CommandPalette
            sites={sites}
            activeSide={activeSide}
            onClose={() => setShowPalette(false)}
            onOpenLocal={() => handleNewLocalTab(activeSide)}
            onConnectSite={(s) => void connectSiteInSide(s, activeSide)}
            onOpenSiteManager={() => setShowSiteManager(true)}
          />
        )}
      </Presence>

      <Presence>
        {hostKeyPrompt && (
          <HostKeyDialog
            prompt={hostKeyPrompt.error}
            onCancel={() => setHostKeyPrompt(null)}
            onTrust={async () => {
              const target = hostKeyPrompt;
              setHostKeyPrompt(null);
              try {
                await api.trustHostKey(target.error.knownHostLine);
              } catch (err) {
                showToast(t('toastTrustFailed', { err: String(err) }));
                return;
              }
              if (target.reconnectTab) {
                void reconnectTabInSide(target.side, target.reconnectTab);
              } else {
                void connectSiteInSide(target.site, target.side);
              }
            }}
          />
        )}
      </Presence>

      <Presence>
        {openWithModal && (
          <OpenWithDialog
            fileName={openWithModal.entry.name}
            isNoExtension={openWithModal.isNoExtension}
            defaultCommand={openWithModal.isNoExtension ? noExtEditorCmd || editorCmd : editorCmd}
            candidates={detectedEditors}
            onCancel={() => setOpenWithModal(null)}
            onConfirm={(cmd, remember) => {
              const target = openWithModal;
              setOpenWithModal(null);
              if (remember) {
                if (target.isNoExtension) {
                  setNoExtEditorCmd(cmd);
                } else {
                  setEditorCmd(cmd === 'xdg-open' ? '' : cmd);
                }
              }
              void launchFileEditor(target.tab, target.entry, cmd);
            }}
          />
        )}
      </Presence>

      <Presence>
        {vaultPrompt && (
          <VaultUnlockModal
            hasVaultFile={vaultPrompt.hasFile}
            onSkip={() => setVaultPrompt(null)}
            onUnlock={async (pwd) => {
              await api.unlockVault(pwd);
              setVaultPrompt(null);
              showToast(t('toastVaultUnlocked'));
            }}
          />
        )}
      </Presence>

      <Presence>
        {approvalQueue.length > 0 && (
          <AgentApprovalDialog
            prompt={approvalQueue[0]}
            onResolve={(approvalId, decision) => {
              setApprovalQueue((prev) => prev.filter((p) => p.id !== approvalId));
              void api.resolveAgentApproval(approvalId, decision);
            }}
          />
        )}
      </Presence>
    </div>
  );
};

export default App;
