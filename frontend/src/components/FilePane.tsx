import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import {
  AppWindow,
  Archive,
  ArrowDown,
  ArrowLeft,
  ArrowRight,
  ArrowRightLeft,
  ArrowUp,
  Check,
  ChevronRight,
  Columns3,
  ClipboardPaste,
  Copy,
  CornerLeftUp,
  Download,
  Eye,
  EyeOff,
  FileCode2,
  FilePlus,
  Folder,
  FolderPlus,
  HardDrive,
  ListChecks,
  MoreHorizontal,
  PackageOpen,
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Server,
  Trash2,
  X,
} from 'lucide-react';
import { FILE_ROW_OVERSCAN } from '../constants/ui';
import type {
  Entry,
  OptionalColumnKey,
  PaneTab,
  RouteMode,
  SortKey,
  TableColumnConfig,
  TaskKind,
} from '../types/models';
import { buildBreadcrumbs, collapseBreadcrumbs } from '../utils/breadcrumbs';
import { parseArchiveName } from '../utils/archive';
import { DEFAULT_COLUMN_CONFIG, OPTIONAL_COLUMN_ORDER, resizeColumnPair } from '../utils/columns';
import { formatBytes, formatMode, formatTime, getVisibleSortedEntries, parentDir, routeBadge } from '../utils/format';
import { useVirtualScroll } from '../utils/useVirtualScroll';
import { FlipGroup, Presence } from '../utils/motion';
import { useI18n } from '../i18n';
import { FileIcon } from './FileIcon';

export interface DragPayload {
  fromPane: 'left' | 'right';
  endpointId: string;
  paths: string[];
}

const TAB_DRAG_MIME = 'application/x-suox-tab';

// Shared in-memory drag state as a reliable fallback alongside DataTransfer
// because WebKitGTK can omit custom MIME types during dragover events.
let activeTabDrag: { fromSide: 'left' | 'right'; tabId: string } | null = null;

function isTabDragEvent(e: React.DragEvent): boolean {
  return activeTabDrag !== null || e.dataTransfer.types.includes(TAB_DRAG_MIME);
}

function readTabDragPayload(e: React.DragEvent): { fromSide: 'left' | 'right'; tabId: string } | null {
  try {
    const raw = e.dataTransfer.getData(TAB_DRAG_MIME);
    if (raw) {
      const parsed = JSON.parse(raw) as { fromSide?: string; tabId?: string };
      if ((parsed.fromSide === 'left' || parsed.fromSide === 'right') && typeof parsed.tabId === 'string') {
        return { fromSide: parsed.fromSide, tabId: parsed.tabId };
      }
    }
  } catch {
    // Fall back to in-memory drag state.
  }
  return activeTabDrag;
}

export interface PaneHandlers {
  onFocusPane: () => void;
  onSelectTab: (tabId: string) => void;
  onCloseTab: (tabId: string) => void;
  onMoveTab: (fromSide: 'left' | 'right', tabId: string, toSide: 'left' | 'right', targetIndex: number) => void;
  onNewLocalTab: () => void;
  onOpenConnectMenu: () => void;
  onNavigate: (tabId: string, newPath: string) => void;
  onHistoryBack: (tabId: string) => void;
  onHistoryForward: (tabId: string) => void;
  onRefresh: (tabId: string) => void;
  onReconnectTab: (tab: PaneTab) => void;
  onToggleHidden: (tabId: string) => void;
  onFilterChange: (tabId: string, filter: string) => void;
  onSortChange: (tabId: string, sortBy: SortKey) => void;
  onSelectionChange: (tabId: string, selectedPaths: string[], focusedIndex: number) => void;
  onMkdir: (tab: PaneTab) => void;
  onCreateFile: (tab: PaneTab) => void;
  onRename: (tab: PaneTab, entry: Entry) => void;
  onLiveView: (tab: PaneTab, entry: Entry) => void;
  onEditFile: (tab: PaneTab, entry: Entry) => void;
  onOpenWith: (tab: PaneTab, entry: Entry) => void;
  onCopyPath: (fullPath: string) => void;
  onCopyEntries: (tab: PaneTab, entries: Entry[]) => void;
  onPasteEntries: (tab: PaneTab, targetDir: string) => void;
  onRemove: (tab: PaneTab, entries: Entry[]) => void;
  onCompress: (tab: PaneTab, entries: Entry[]) => void;
  onExtract: (tab: PaneTab, entry: Entry, intoSubdir: boolean) => void;
  onDownloadSnapshot: (tab: PaneTab, entries: Entry[]) => void;
  onTransferToOpposite: (tab: PaneTab, entries: Entry[], kind: TaskKind) => void;
  onDropCopy: (payload: DragPayload, dstTab: PaneTab, targetDir: string) => void;
  onDragStartCrossPane: (srcEndpoint: string, entries: Entry[]) => void;
  onDragEndCrossPane: () => void;
}

interface ContextMenuState {
  x: number;
  y: number;
  entry?: Entry;
}

interface ColumnMenuState {
  x: number;
  y: number;
}

interface FilePaneProps {
  side: 'left' | 'right';
  active: boolean;
  tabs: PaneTab[];
  activeTabId: string;
  clipboardEndpoint?: string;
  predictedDropRoute?: RouteMode | null;
  columnConfig: TableColumnConfig;
  onChangeColumnConfig: (updater: (cur: TableColumnConfig) => TableColumnConfig) => void;
  fontSize: number;
  rowHeight: number;
  handlers: PaneHandlers;
  focusPathSignal: number;
  focusFilterSignal: number;
}

interface RowHandlers {
  onClick: (e: React.MouseEvent, entry: Entry, index: number) => void;
  onCheck: (entry: Entry, index: number) => void;
  onDoubleClick: (entry: Entry) => void;
  onContextMenu: (e: React.MouseEvent, entry: Entry, index: number) => void;
  onDragStart: (e: React.DragEvent, entry: Entry) => void;
  onDragEnd: () => void;
  onDragOver: (e: React.DragEvent, entry: Entry) => void;
  onDragLeave: (entry: Entry) => void;
  onDrop: (e: React.DragEvent, entry: Entry) => void;
}

// Placeholder rows while a directory with no cached entries loads. They fade in
// after a short delay (see .skeleton-row) so fast listings never flash them.
const SKELETON_NAME_WIDTHS = [62, 48, 74, 55, 40, 68, 51, 44];

const SkeletonRows: React.FC<{ rowHeight: number; optionalCols: number }> = React.memo(({ rowHeight, optionalCols }) => (
  <>
    {SKELETON_NAME_WIDTHS.map((width, i) => (
      <tr key={i} className="skeleton-row" style={{ height: `${rowHeight}px` }} aria-hidden="true">
        <td className="py-0.5 pl-2.5 pr-2 max-w-0">
          <div className="flex items-center gap-2 min-w-0">
            <span className="skeleton-bar w-3.5 h-3.5 shrink-0" style={{ animationDelay: `${i * 70}ms` }} />
            <span className="skeleton-bar h-2" style={{ width: `${width}%`, animationDelay: `${i * 70}ms` }} />
          </div>
        </td>
        {Array.from({ length: optionalCols }, (_, c) => (
          <td key={c} className="py-0.5 px-2.5">
            <span className="skeleton-bar block h-2 w-3/5" style={{ animationDelay: `${i * 70}ms` }} />
          </td>
        ))}
      </tr>
    ))}
  </>
));
SkeletonRows.displayName = 'SkeletonRows';

const FileRow: React.FC<{
  entry: Entry;
  index: number;
  paneActive: boolean;
  isSelected: boolean;
  selectionMode: boolean;
  isDropTarget: boolean;
  showSize: boolean;
  showPerms: boolean;
  showMtime: boolean;
  fontSize: number;
  rowHeight: number;
  rowHandlers: RowHandlers;
}> = React.memo(
  ({ entry, index, paneActive, isSelected, selectionMode, isDropTarget, showSize, showPerms, showMtime, fontSize, rowHeight, rowHandlers }) => {
    const metaFontSize = Math.max(10, fontSize - 1);
    const iconCls = fontSize >= 15 ? 'w-4 h-4 shrink-0' : 'w-3.5 h-3.5 shrink-0';
    return (
      <tr
        style={{
          height: `${rowHeight}px`,
          backgroundColor: isSelected
            ? paneActive
              ? 'var(--bg-selected)'
              : 'var(--bg-selected-inactive)'
            : undefined,
        }}
        draggable
        onDragStart={(e) => rowHandlers.onDragStart(e, entry)}
        onDragEnd={rowHandlers.onDragEnd}
        onDragOver={(e) => rowHandlers.onDragOver(e, entry)}
        onDragLeave={() => rowHandlers.onDragLeave(entry)}
        onDrop={(e) => rowHandlers.onDrop(e, entry)}
        onClick={(e) => rowHandlers.onClick(e, entry, index)}
        onDoubleClick={() => rowHandlers.onDoubleClick(entry)}
        onContextMenu={(e) => rowHandlers.onContextMenu(e, entry, index)}
        className={`cursor-default ${
          isDropTarget
            ? 'ring-1 ring-inset ring-[var(--accent)] bg-[var(--accent-soft)]'
            : isSelected
              ? 'text-[var(--text-primary)]'
              : 'hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
        }`}
      >
        <td className="py-0.5 pl-3 pr-2 max-w-0">
          <div className="flex items-center gap-2 min-w-0">
            {selectionMode && (
              <input
                type="checkbox"
                aria-label={entry.name}
                checked={isSelected}
                onClick={(e) => e.stopPropagation()}
                onDoubleClick={(e) => e.stopPropagation()}
                onDragStart={(e) => { e.preventDefault(); e.stopPropagation(); }}
                onChange={() => rowHandlers.onCheck(entry, index)}
                className="h-3.5 w-3.5 shrink-0 cursor-pointer accent-[var(--accent-solid)]"
              />
            )}
            <FileIcon entry={entry} className={iconCls} />
            <span className="truncate font-sans font-[450]" style={{ fontSize: `${fontSize}px` }}>
              {entry.name}
            </span>
            {entry.isSymlink && entry.linkTarget && (
              <span
                className="text-[var(--text-muted)] truncate shrink-0 max-w-[40%] font-mono"
                style={{ fontSize: `${Math.max(10, fontSize - 2)}px` }}
              >
                → {entry.linkTarget}
              </span>
            )}
          </div>
        </td>
        {showSize && (
          <td
            className="py-0.5 px-2.5 text-right font-mono tabular-nums text-[var(--text-muted)] whitespace-nowrap overflow-hidden text-ellipsis"
            style={{ fontSize: `${metaFontSize}px` }}
          >
            {entry.isDir ? '—' : formatBytes(entry.size)}
          </td>
        )}
        {showPerms && (
          <td
            className="py-0.5 px-2.5 text-right font-mono tabular-nums text-[var(--text-muted)] whitespace-nowrap overflow-hidden text-ellipsis"
            style={{ fontSize: `${metaFontSize}px` }}
          >
            {formatMode(entry.mode, entry.isDir, entry.isSymlink)}
          </td>
        )}
        {showMtime && (
          <td
            className="py-0.5 px-2.5 text-right font-mono tabular-nums text-[var(--text-muted)] whitespace-nowrap overflow-hidden text-ellipsis"
            style={{ fontSize: `${metaFontSize}px` }}
          >
            {formatTime(entry.modTimeUnix)}
          </td>
        )}
      </tr>
    );
  },
);
FileRow.displayName = 'FileRow';

const FilePaneInner: React.FC<FilePaneProps> = ({
  side,
  active,
  tabs,
  activeTabId,
  clipboardEndpoint,
  predictedDropRoute,
  columnConfig,
  onChangeColumnConfig,
  fontSize,
  rowHeight,
  handlers,
  focusPathSignal,
  focusFilterSignal,
}) => {
  const { t } = useI18n();
  const tab = tabs.find((x) => x.id === activeTabId) ?? tabs[0];
  const [editingPath, setEditingPath] = useState(false);
  const [pathInput, setPathInput] = useState(tab?.path ?? '/');
  const [pathBarWidth, setPathBarWidth] = useState(360);
  const [collapsedMenuOpen, setCollapsedMenuOpen] = useState(false);
  const [dragOver, setDragOver] = useState(false);
  const [dropRowPath, setDropRowPath] = useState<string | null>(null);
  const [draggingTabId, setDraggingTabId] = useState<string | null>(null);
  const [tabDropIndex, setTabDropIndex] = useState<number | null>(null);
  const [selectionMode, setSelectionMode] = useState(false);
  const [ctxMenu, setCtxMenu] = useState<ContextMenuState | null>(null);
  const ctxMenuRef = useRef<HTMLDivElement>(null);
  const [colMenu, setColMenu] = useState<ColumnMenuState | null>(null);
  const [resizingCol, setResizingCol] = useState<OptionalColumnKey | null>(null);

  const pathBarRef = useRef<HTMLDivElement>(null);
  const pathInputRef = useRef<HTMLInputElement>(null);
  const filterInputRef = useRef<HTMLInputElement>(null);
  const nameThRef = useRef<HTMLTableCellElement>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const { scrollTop, viewportHeight, onScroll, resetScroll } = useVirtualScroll(scrollRef, 600);

  const enterPathEdit = useCallback(() => {
    setCollapsedMenuOpen(false);
    setEditingPath(true);
    setTimeout(() => {
      pathInputRef.current?.focus();
      pathInputRef.current?.select();
    }, 0);
  }, []);

  useEffect(() => {
    if (tab) {
      setPathInput(tab.path);
      setEditingPath(false);
      setCollapsedMenuOpen(false);
      resetScroll();
    }
  }, [tab?.id, tab?.path, resetScroll]);

  useEffect(() => {
    const el = pathBarRef.current;
    if (!el) return;
    setPathBarWidth(el.clientWidth || 360);
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver((entries) => {
      for (const entry of entries) {
        if (entry.contentRect.width > 0) {
          setPathBarWidth(entry.contentRect.width);
        }
      }
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [editingPath]);

  useEffect(() => {
    if (active && focusPathSignal > 0) {
      enterPathEdit();
    }
  }, [focusPathSignal, active, enterPathEdit]);

  useEffect(() => {
    if (active && focusFilterSignal > 0) {
      const el = filterInputRef.current;
      if (!el) return;
      el.focus();
      if (el.value) el.select();
    }
  }, [focusFilterSignal, active]);

  // Dismiss floating menus on outside click or Escape key.
  useEffect(() => {
    if (!ctxMenu && !colMenu && !collapsedMenuOpen) return;
    const closeAll = () => {
      setCtxMenu(null);
      setColMenu(null);
      setCollapsedMenuOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') closeAll();
    };
    window.addEventListener('click', closeAll);
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('click', closeAll);
      window.removeEventListener('keydown', onKey);
    };
  }, [ctxMenu, colMenu, collapsedMenuOpen]);

  const visibleEntries = useMemo(
    () => getVisibleSortedEntries(tab),
    [tab?.entries, tab?.filter, tab?.showHidden, tab?.sortBy, tab?.sortAsc],
  );
  const selectedSet = useMemo(() => new Set(tab?.selectedPaths ?? []), [tab?.selectedPaths]);
  const selectedEntries = useMemo(
    () => visibleEntries.filter((e) => selectedSet.has(e.path)),
    [visibleEntries, selectedSet],
  );
  const allVisibleSelected = visibleEntries.length > 0 && selectedEntries.length === visibleEntries.length;
  const selectedFileStats = useMemo(() => {
    let bytes = 0;
    let fileCount = 0;
    for (const e of selectedEntries) {
      if (!e.isDir) {
        bytes += e.size;
        fileCount++;
      }
    }
    return { bytes, fileCount };
  }, [selectedEntries]);

  const tabPath = tab?.path ?? '/';
  const breadcrumbs = useMemo(() => buildBreadcrumbs(tabPath), [tabPath]);
  const collapsedCrumbs = useMemo(
    () => collapseBreadcrumbs(breadcrumbs, pathBarWidth),
    [breadcrumbs, pathBarWidth],
  );

  const visibleOptionalCols = useMemo(
    () => OPTIONAL_COLUMN_ORDER.filter((col) => columnConfig.visible[col]),
    [columnConfig.visible],
  );
  const colCount = 1 + visibleOptionalCols.length;

  const paneRef = useRef({ tab, visibleEntries, selectedSet, selectedEntries });
  paneRef.current = { tab, visibleEntries, selectedSet, selectedEntries };

  const handleDropIntoDir = useCallback(
    (e: React.DragEvent, targetDir: string) => {
      if (isTabDragEvent(e)) return;
      e.preventDefault();
      e.stopPropagation();
      setDragOver(false);
      setDropRowPath(null);
      handlers.onDragEndCrossPane();
      const raw = e.dataTransfer.getData('application/x-suox');
      if (!raw) return;
      try {
        const payload = JSON.parse(raw) as DragPayload;
        const cur = paneRef.current.tab;
        if (!cur) return;
        if (payload.fromPane === side && targetDir === cur.path && payload.endpointId === cur.endpointId) {
          return;
        }
        handlers.onDropCopy(payload, cur, targetDir);
      } catch {
        // Ignore malformed external drag payloads.
      }
    },
    [handlers, side],
  );

  const handlePaneDragOver = useCallback((e: React.DragEvent, targetDir?: string) => {
    if (isTabDragEvent(e)) return;
    if (!e.dataTransfer.types.includes('application/x-suox')) return;
    e.preventDefault();
    if (targetDir !== undefined) {
      e.stopPropagation();
      setDropRowPath(targetDir);
    }
    e.dataTransfer.dropEffect = 'copy';
    setDragOver(true);
  }, []);

  const toggleEntrySelection = useCallback((entry: Entry, index: number) => {
    const { tab: cur, selectedEntries: visibleSelection } = paneRef.current;
    if (!cur) return;
    handlers.onFocusPane();
    const next = new Set(selectionMode ? visibleSelection.map((item) => item.path) : cur.selectedPaths);
    if (next.has(entry.path)) next.delete(entry.path);
    else next.add(entry.path);
    handlers.onSelectionChange(cur.id, [...next], index);
  }, [handlers, selectionMode]);

  const rowHandlers = useMemo<RowHandlers>(
    () => ({
      onClick: (e, entry, index) => {
        const { tab: cur, visibleEntries: list } = paneRef.current;
        if (!cur) return;
        handlers.onFocusPane();
        if (e.ctrlKey || e.metaKey) {
          toggleEntrySelection(entry, index);
        } else if (e.shiftKey && cur.focusedIndex >= 0 && cur.focusedIndex < list.length) {
          const lo = Math.min(cur.focusedIndex, index);
          const hi = Math.max(cur.focusedIndex, index);
          handlers.onSelectionChange(
            cur.id,
            list.slice(lo, hi + 1).map((x) => x.path),
            index,
          );
        } else if (selectionMode) {
          toggleEntrySelection(entry, index);
        } else {
          handlers.onSelectionChange(cur.id, [entry.path], index);
        }
      },
      onCheck: toggleEntrySelection,
      onDoubleClick: (entry) => {
        const cur = paneRef.current.tab;
        if (!cur) return;
        if (entry.isDir) {
          handlers.onNavigate(cur.id, entry.path);
        } else {
          handlers.onEditFile(cur, entry);
        }
      },
      onContextMenu: (e, entry, index) => {
        e.preventDefault();
        e.stopPropagation();
        const { tab: cur, selectedSet: sel } = paneRef.current;
        if (!cur) return;
        handlers.onFocusPane();
        setColMenu(null);
        if (!sel.has(entry.path)) {
          handlers.onSelectionChange(cur.id, [entry.path], index);
        }
        const menuW = 236;
        const menuH = 400;
        const x = Math.min(e.clientX, window.innerWidth - menuW - 8);
        const y = Math.min(e.clientY, window.innerHeight - menuH - 8);
        setCtxMenu({ x: Math.max(8, x), y: Math.max(8, y), entry });
      },
      onDragStart: (e, entry) => {
        const { tab: cur, selectedSet: sel, selectedEntries: selEntries } = paneRef.current;
        if (!cur) return;
        const entries = sel.has(entry.path) && selEntries.length > 0 ? selEntries : [entry];
        const paths = entries.map((item) => item.path);
        const payload: DragPayload = { fromPane: side, endpointId: cur.endpointId, paths };
        e.dataTransfer.setData('application/x-suox', JSON.stringify(payload));
        e.dataTransfer.effectAllowed = 'copy';
        handlers.onDragStartCrossPane(cur.endpointId, entries);
      },
      onDragEnd: () => handlers.onDragEndCrossPane(),
      onDragOver: (e, entry) => {
        if (entry.isDir) handlePaneDragOver(e, entry.path);
      },
      onDragLeave: (entry) => setDropRowPath((cur) => (cur === entry.path ? null : cur)),
      onDrop: (e, entry) => {
        if (entry.isDir) handleDropIntoDir(e, entry.path);
      },
    }),
    [handlers, side, handleDropIntoDir, handlePaneDragOver, selectionMode, toggleEntrySelection],
  );

  const openPaneContextMenu = useCallback(
    (e: React.MouseEvent) => {
      e.preventDefault();
      e.stopPropagation();
      handlers.onFocusPane();
      setColMenu(null);
      const menuW = 224;
      const menuH = 190;
      const x = Math.min(e.clientX, window.innerWidth - menuW - 8);
      const y = Math.min(e.clientY, window.innerHeight - menuH - 8);
      setCtxMenu({ x: Math.max(8, x), y: Math.max(8, y) });
    },
    [handlers],
  );

  useLayoutEffect(() => {
    if (!ctxMenu || !ctxMenuRef.current) return;
    const { width, height } = ctxMenuRef.current.getBoundingClientRect();
    const x = Math.max(8, Math.min(ctxMenu.x, window.innerWidth - width - 8));
    const y = Math.max(8, Math.min(ctxMenu.y, window.innerHeight - height - 8));
    if (x !== ctxMenu.x || y !== ctxMenu.y) setCtxMenu({ ...ctxMenu, x, y });
  }, [ctxMenu, clipboardEndpoint, selectedEntries.length]);

  const openColumnMenuAt = useCallback((clientX: number, clientY: number) => {
    setCtxMenu(null);
    const menuW = 190;
    const menuH = 176;
    const x = Math.min(clientX, window.innerWidth - menuW - 8);
    const y = Math.min(clientY, window.innerHeight - menuH - 8);
    setColMenu({ x: Math.max(8, x), y: Math.max(8, y) });
  }, []);

  const handleColumnResizeStart = useCallback(
    (e: React.MouseEvent, leftCol: OptionalColumnKey | null, rightCol: OptionalColumnKey) => {
      e.preventDefault();
      e.stopPropagation();
      const startX = e.clientX;
      const startWidths = { ...columnConfig.widths };
      const startNameWidth = nameThRef.current?.getBoundingClientRect().width ?? 240;
      setResizingCol(rightCol);
      document.body.style.cursor = 'col-resize';

      const onMove = (ev: MouseEvent) => {
        const dx = ev.clientX - startX;
        const nextWidths = resizeColumnPair(startWidths, leftCol, rightCol, dx, startNameWidth);
        onChangeColumnConfig((cur) => ({ ...cur, widths: nextWidths }));
      };
      const onUp = () => {
        setResizingCol(null);
        document.body.style.cursor = '';
        window.removeEventListener('mousemove', onMove);
        window.removeEventListener('mouseup', onUp);
      };
      window.addEventListener('mousemove', onMove);
      window.addEventListener('mouseup', onUp);
    },
    [columnConfig.widths, onChangeColumnConfig],
  );

  const handleResetColumnWidths = useCallback(
    (e?: React.MouseEvent) => {
      e?.stopPropagation();
      onChangeColumnConfig((cur) => ({ ...cur, widths: { ...DEFAULT_COLUMN_CONFIG.widths } }));
    },
    [onChangeColumnConfig],
  );

  const toggleColumnVisibility = useCallback(
    (col: OptionalColumnKey) => {
      onChangeColumnConfig((cur) => ({
        ...cur,
        visible: { ...cur.visible, [col]: !cur.visible[col] },
      }));
    },
    [onChangeColumnConfig],
  );

  // Keep keyboard-focused row visible inside the virtualized viewport.
  const focusedIdx = tab?.focusedIndex ?? -1;
  const hasParent = tabPath !== '/' && tabPath !== '';
  useEffect(() => {
    const el = scrollRef.current;
    if (!el || focusedIdx < 0) return;
    const rowTop = (hasParent ? focusedIdx + 1 : focusedIdx) * rowHeight;
    const rowBottom = rowTop + rowHeight;
    if (rowTop < el.scrollTop) {
      el.scrollTop = rowTop;
    } else if (rowBottom > el.scrollTop + el.clientHeight) {
      el.scrollTop = Math.max(0, rowBottom - el.clientHeight);
    }
  }, [focusedIdx, hasParent, rowHeight]);

  if (!tab) return null;

  const isRemote = tab.endpointId !== 'local';
  const canBack = tab.historyIndex > 0;
  const canForward = tab.historyIndex < tab.history.length - 1;
  const parentPath = parentDir(tab.path);

  const renderSortIcon = (col: SortKey) => {
    if (tab.sortBy !== col) return null;
    return tab.sortAsc ? (
      <ArrowUp className="w-3 h-3 shrink-0 text-blue-500" />
    ) : (
      <ArrowDown className="w-3 h-3 shrink-0 text-blue-500" />
    );
  };

  const predictedBadge = predictedDropRoute ? routeBadge(predictedDropRoute) : null;

  const total = visibleEntries.length;
  const startIdx = Math.max(0, Math.floor(scrollTop / rowHeight) - FILE_ROW_OVERSCAN);
  const endIdx = Math.min(total, startIdx + Math.ceil(viewportHeight / rowHeight) + FILE_ROW_OVERSCAN * 2);
  const topPad = startIdx * rowHeight;
  const bottomPad = Math.max(0, (total - endIdx) * rowHeight);
  const windowEntries = visibleEntries.slice(startIdx, endIdx);

  const hasEntryOrSelectionActions = Boolean(ctxMenu?.entry || selectedEntries.length > 0);
  const lastBreadcrumbPath = breadcrumbs[breadcrumbs.length - 1]?.fullPath;
  const headerFontSize = Math.max(11, Math.min(14, fontSize - 1));
  const headerHeight = Math.max(28, rowHeight + 2);

  const columnMeta: Record<OptionalColumnKey, { label: string; sortKey?: SortKey }> = {
    size: { label: t('colSize'), sortKey: 'size' },
    perms: { label: t('colPerms') },
    mtime: { label: t('colModified'), sortKey: 'mtime' },
  };

  return (
    <div
      onMouseDown={handlers.onFocusPane}
      onDragOver={handlePaneDragOver}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) {
          setDragOver(false);
          setDropRowPath(null);
        }
      }}
      onDrop={(e) => handleDropIntoDir(e, tab.path)}
      className="relative flex flex-col h-full min-w-0 bg-[var(--bg-canvas)] overflow-hidden"
    >
      {/* Subtle 2px top focus bar (no 4-sided glow box) */}
      <div
        aria-hidden="true"
        className="h-[2px] w-full shrink-0 transition-colors"
        style={{ backgroundColor: active ? 'var(--accent)' : 'transparent', opacity: active ? 0.85 : 0 }}
      />

      {/* Multi-Tab Bar (Libadwaita flat pill tabs) */}
      <div
        onDragOver={(e) => {
          if (!isTabDragEvent(e)) return;
          e.preventDefault();
          e.stopPropagation();
          e.dataTransfer.dropEffect = 'move';
          setTabDropIndex((cur) => (cur === tabs.length ? cur : tabs.length));
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node)) {
            setTabDropIndex(null);
          }
        }}
        onDrop={(e) => {
          if (!isTabDragEvent(e)) return;
          e.preventDefault();
          e.stopPropagation();
          const payload = readTabDragPayload(e);
          const targetIdx = tabDropIndex ?? tabs.length;
          activeTabDrag = null;
          setDraggingTabId(null);
          setTabDropIndex(null);
          if (payload) {
            handlers.onMoveTab(payload.fromSide, payload.tabId, side, targetIdx);
          }
        }}
        className={`h-9 flex items-center gap-1 px-2 border-b border-[var(--border-subtle)] overflow-x-auto overflow-y-hidden [&::-webkit-scrollbar]:h-1 shrink-0 select-none transition-colors ${
          tabDropIndex !== null ? 'bg-[var(--accent-soft)]' : 'bg-[var(--bg-surface)]'
        }`}
      >
        <FlipGroup flipKeys={tabs.map((x) => x.id)}>
          {tabs.map((item, idx) => {
            const isCur = item.id === tab.id;
            const remote = item.endpointId !== 'local';
            const isDragging = draggingTabId === item.id;
            const showLeftMarker = tabDropIndex === idx;
            const showRightMarker = idx === tabs.length - 1 && tabDropIndex === tabs.length;
            return (
              <div
                key={item.id}
                data-flip-key={item.id}
                draggable
                onClick={() => handlers.onSelectTab(item.id)}
                onDragStart={(e) => {
                  e.stopPropagation();
                  activeTabDrag = { fromSide: side, tabId: item.id };
                  setDraggingTabId(item.id);
                  e.dataTransfer.setData(TAB_DRAG_MIME, JSON.stringify({ fromSide: side, tabId: item.id }));
                  e.dataTransfer.effectAllowed = 'move';
                }}
                onDragEnd={() => {
                  activeTabDrag = null;
                  setDraggingTabId(null);
                  setTabDropIndex(null);
                }}
                onDragOver={(e) => {
                  if (!isTabDragEvent(e)) return;
                  e.preventDefault();
                  e.stopPropagation();
                  e.dataTransfer.dropEffect = 'move';
                  const rect = e.currentTarget.getBoundingClientRect();
                  const nextIdx = e.clientX < rect.left + rect.width / 2 ? idx : idx + 1;
                  setTabDropIndex((cur) => (cur === nextIdx ? cur : nextIdx));
                }}
                onDrop={(e) => {
                  if (!isTabDragEvent(e)) return;
                  e.preventDefault();
                  e.stopPropagation();
                  const payload = readTabDragPayload(e);
                  const rect = e.currentTarget.getBoundingClientRect();
                  const targetIdx = e.clientX < rect.left + rect.width / 2 ? idx : idx + 1;
                  activeTabDrag = null;
                  setDraggingTabId(null);
                  setTabDropIndex(null);
                  if (payload) {
                    handlers.onMoveTab(payload.fromSide, payload.tabId, side, targetIdx);
                  }
                }}
                className={`relative group flex items-center gap-1.5 px-2.5 h-6 text-xs leading-none rounded-md cursor-pointer max-w-[180px] shrink-0 transition-colors ${
                  isCur
                    ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                    : 'bg-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                } ${isDragging ? 'opacity-45' : ''}`}
              >
                {showLeftMarker && (
                  <span className="pointer-events-none absolute -left-[3px] top-1 bottom-1 w-0.5 rounded-full bg-[var(--accent)]" />
                )}
                {showRightMarker && (
                  <span className="pointer-events-none absolute -right-[3px] top-1 bottom-1 w-0.5 rounded-full bg-[var(--accent)]" />
                )}
                {remote ? (
                  <span
                    className="w-1.5 h-1.5 rounded-full shrink-0"
                    style={{ backgroundColor: item.error ? 'var(--status-danger)' : 'var(--status-ok)' }}
                  />
                ) : (
                  <HardDrive className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                )}
                <span className="truncate">{remote ? item.title : t('localTabTitle')}</span>
                {tabs.length > 1 && (
                  <button
                    draggable={false}
                    onDragStart={(ev) => ev.preventDefault()}
                    onClick={(ev) => {
                      ev.stopPropagation();
                      handlers.onCloseTab(item.id);
                    }}
                    className="opacity-45 group-hover:opacity-100 hover:text-[var(--status-danger)] ml-0.5 rounded p-0.5"
                    title={t('closeTabTip')}
                  >
                    <X className="w-3 h-3" />
                  </button>
                )}
              </div>
            );
          })}
        </FlipGroup>

        <div className="h-6 flex items-center gap-0.5 ml-0.5 shrink-0">
          <button
            onClick={handlers.onNewLocalTab}
            className="h-6 w-6 flex items-center justify-center rounded-md text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors"
            title={t('newLocalTabTip')}
          >
            <Plus className="w-3.5 h-3.5" />
          </button>
          <button
            onClick={handlers.onOpenConnectMenu}
            className="h-6 px-2 rounded-md text-xs leading-none font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors flex items-center gap-1.5"
            title={t('connectSiteTip')}
          >
            <Server className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
            <span>{t('connectBtn')}</span>
          </button>
        </div>
      </div>

      {/* Navigation, Click-to-Edit Smart Breadcrumb Path Bar & Compact Controls */}
      <div className="h-9 flex items-center gap-1.5 px-2 bg-[var(--bg-canvas)] border-b border-[var(--border-subtle)] shrink-0">
        <div className="flex items-center shrink-0">
          <button
            disabled={!canBack}
            onClick={() => handlers.onHistoryBack(tab.id)}
            className="h-6 w-6 flex items-center justify-center rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] disabled:opacity-30 transition-colors"
            title={t('backTip')}
          >
            <ArrowLeft className="w-3.5 h-3.5" />
          </button>
          <button
            disabled={!canForward}
            onClick={() => handlers.onHistoryForward(tab.id)}
            className="h-6 w-6 flex items-center justify-center rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] disabled:opacity-30 transition-colors"
            title={t('forwardTip')}
          >
            <ArrowRight className="w-3.5 h-3.5" />
          </button>
          <button
            onClick={() => handlers.onNavigate(tab.id, parentPath)}
            className="h-6 w-6 flex items-center justify-center rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] transition-colors"
            title={t('upTip')}
          >
            <ArrowUp className="w-3.5 h-3.5" />
          </button>
        </div>

        {/* Click-to-edit smart breadcrumb bar without any horizontal scrollbar */}
        {editingPath ? (
          <form
            className="flex-1 min-w-0"
            onSubmit={(e) => {
              e.preventDefault();
              setEditingPath(false);
              handlers.onNavigate(tab.id, pathInput.trim() || '/');
            }}
          >
            <input
              ref={pathInputRef}
              value={pathInput}
              onChange={(e) => setPathInput(e.target.value)}
              onBlur={() => setEditingPath(false)}
              onKeyDown={(e) => {
                if (e.key === 'Escape') {
                  setPathInput(tab.path);
                  setEditingPath(false);
                }
              }}
              className="w-full h-6 px-2.5 text-xs font-mono bg-[var(--bg-input)] border border-[var(--accent)] rounded-md text-[var(--text-primary)] focus:outline-none"
              placeholder="/path/to/dir"
            />
          </form>
        ) : (
          <div
            ref={pathBarRef}
            onClick={enterPathEdit}
            className="relative flex-1 min-w-0 h-6 flex items-center gap-0.5 px-2 bg-[var(--bg-surface)] border border-transparent hover:border-[var(--border-subtle)] rounded-md text-xs font-mono cursor-text transition-colors"
            title={`${tab.path} — ${t('editPathTip')}`}
          >
            <div className="flex items-center gap-0.5 min-w-0 flex-1 overflow-hidden whitespace-nowrap">
              {collapsedCrumbs.leading.map((bc, idx) => {
                const isLast =
                  collapsedCrumbs.collapsed.length === 0 &&
                  collapsedCrumbs.trailing.length === 0 &&
                  bc.fullPath === lastBreadcrumbPath;
                return (
                  <React.Fragment key={bc.fullPath}>
                    {idx > 1 && <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0 opacity-70" />}
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        if (isLast) {
                          enterPathEdit();
                        } else {
                          handlers.onNavigate(tab.id, bc.fullPath);
                        }
                      }}
                      className={`px-1 py-0.5 rounded hover:bg-[var(--bg-hover)] transition-colors ${
                        isLast
                          ? 'text-[var(--text-primary)] font-semibold truncate cursor-text'
                          : 'text-[var(--text-muted)] hover:text-[var(--text-primary)] shrink-0 cursor-pointer'
                      }`}
                    >
                      {bc.label}
                    </button>
                  </React.Fragment>
                );
              })}

              {collapsedCrumbs.collapsed.length > 0 && (
                <>
                  <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0 opacity-70" />
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      setCollapsedMenuOpen((v) => !v);
                    }}
                    className="h-5 px-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] flex items-center justify-center shrink-0 cursor-pointer"
                    title={t('pathCollapsedTip')}
                  >
                    <MoreHorizontal className="w-3.5 h-3.5" />
                  </button>
                </>
              )}

              {collapsedCrumbs.trailing.map((bc) => {
                const isLast = bc.fullPath === lastBreadcrumbPath;
                return (
                  <React.Fragment key={bc.fullPath}>
                    <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0 opacity-70" />
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        if (isLast) {
                          enterPathEdit();
                        } else {
                          handlers.onNavigate(tab.id, bc.fullPath);
                        }
                      }}
                      className={`px-1 py-0.5 rounded hover:bg-[var(--bg-hover)] transition-colors ${
                        isLast
                          ? 'text-[var(--text-primary)] font-semibold truncate cursor-text'
                          : 'text-[var(--text-muted)] hover:text-[var(--text-primary)] shrink-0 cursor-pointer'
                      }`}
                    >
                      {bc.label}
                    </button>
                  </React.Fragment>
                );
              })}
            </div>

            <Presence variant="menu">
              {collapsedMenuOpen && collapsedCrumbs.collapsed.length > 0 && (
                <div
                  onClick={(e) => e.stopPropagation()}
                  className="absolute left-6 top-8 z-40 min-w-[160px] max-w-[260px] py-1 rounded-md bg-[var(--bg-surface)] border border-[var(--border-strong)] shadow-xl text-xs font-mono"
                >
                  {collapsedCrumbs.collapsed.map((bc) => (
                    <button
                      key={bc.fullPath}
                      type="button"
                      onClick={() => {
                        setCollapsedMenuOpen(false);
                        handlers.onNavigate(tab.id, bc.fullPath);
                      }}
                      className="w-full px-2.5 py-1 text-left text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] flex items-center gap-1.5 truncate"
                      title={bc.fullPath}
                    >
                      <Folder className="w-3.5 h-3.5 text-[var(--icon-folder)] shrink-0" />
                      <span className="truncate">{bc.label}</span>
                    </button>
                  ))}
                </div>
              )}
            </Presence>
          </div>
        )}

        {/* Compact Filter Box (expands smoothly on focus) */}
        <div className="relative w-24 focus-within:w-36 transition-[width] duration-150 shrink-0">
          <Search className="w-3 h-3 text-[var(--text-muted)] absolute left-2 top-1/2 -translate-y-1/2 pointer-events-none" />
          <input
            ref={filterInputRef}
            value={tab.filter}
            onChange={(e) => handlers.onFilterChange(tab.id, e.target.value)}
            placeholder={t('filterPlaceholder')}
            className="w-full h-6 pl-6 pr-5 text-xs bg-[var(--bg-surface)] border border-transparent hover:border-[var(--border-subtle)] focus:border-[var(--accent)] focus:bg-[var(--bg-input)] rounded-md text-[var(--text-primary)] focus:outline-none transition-colors"
          />
          {tab.filter && (
            <button
              type="button"
              onClick={() => handlers.onFilterChange(tab.id, '')}
              className="absolute right-1.5 top-1/2 -translate-y-1/2 text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              title={t('clearFilterTip')}
            >
              <X className="w-3 h-3" />
            </button>
          )}
        </div>

        <div className="flex items-center shrink-0">
          <button
            type="button"
            aria-pressed={selectionMode}
            title={t('multiSelect')}
            onClick={() => setSelectionMode((value) => !value)}
            className={`h-6 flex items-center gap-1 rounded-md px-1.5 text-[11px] hover:bg-[var(--bg-hover)] ${selectionMode ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]' : 'text-[var(--text-muted)]'}`}
          >
            <ListChecks className="h-3.5 w-3.5" />
            {t('multiSelect')}
          </button>
          <button
            onClick={() => handlers.onRefresh(tab.id)}
            className="h-6 w-6 flex items-center justify-center rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] transition-colors"
            title={t('refreshTip')}
          >
            <RefreshCw className={`w-3.5 h-3.5 ${tab.loading ? 'animate-spin text-[var(--accent)]' : ''}`} />
          </button>
          <button
            onClick={() => handlers.onToggleHidden(tab.id)}
            className={`h-6 w-6 flex items-center justify-center rounded-md hover:bg-[var(--bg-hover)] transition-colors ${
              tab.showHidden ? 'text-[var(--accent-text)] bg-[var(--accent-soft)]' : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
            }`}
            title={t('toggleHiddenTip')}
          >
            {tab.showHidden ? <Eye className="w-3.5 h-3.5" /> : <EyeOff className="w-3.5 h-3.5" />}
          </button>
        </div>
      </div>

      {/* Error Banner */}
      {tab.error && (
        <div className="px-3 py-1.5 text-xs bg-[var(--bg-surface)] text-[var(--status-danger)] border-b border-[var(--border-subtle)] shrink-0 flex items-center justify-between gap-2">
          <span className="truncate min-w-0" title={tab.error}>
            {tab.error}
          </span>
          {tab.endpointId.startsWith('sftp:') && (
            <button
              type="button"
              disabled={tab.loading}
              onClick={() => handlers.onReconnectTab(tab)}
              className="h-6 px-2.5 rounded-md border border-[var(--border-strong)] bg-[var(--bg-elevated)] hover:opacity-90 text-[var(--text-primary)] text-[11px] font-medium inline-flex items-center gap-1 shrink-0 disabled:opacity-50 transition-colors"
            >
              <RefreshCw className={`w-3 h-3 ${tab.loading ? 'animate-spin' : ''}`} />
              <span>{t('reconnectBtn')}</span>
            </button>
          )}
        </div>
      )}

      {/* Virtualized Sortable, Resizable & Customizable File Table */}
      <div
        ref={scrollRef}
        onScroll={onScroll}
        onContextMenu={openPaneContextMenu}
        className="flex-1 overflow-auto select-none min-h-0"
      >
        <table className="w-full text-xs border-collapse table-fixed">
          <colgroup>
            <col />
            {visibleOptionalCols.map((col) => (
              <col key={col} style={{ width: `${columnConfig.widths[col]}px` }} />
            ))}
          </colgroup>

          <thead
            onContextMenu={(e) => {
              e.preventDefault();
              e.stopPropagation();
              handlers.onFocusPane();
              openColumnMenuAt(e.clientX, e.clientY);
            }}
            className="sticky top-0 bg-[var(--bg-surface)] text-[var(--text-muted)] z-10 border-b border-[var(--border-subtle)]"
          >
            <tr style={{ height: `${headerHeight}px` }}>
              <th
                ref={nameThRef}
                onClick={() => handlers.onSortChange(tab.id, 'name')}
                style={{ height: `${headerHeight}px`, fontSize: `${headerFontSize}px` }}
                className="p-0 font-medium text-left cursor-pointer hover:text-[var(--text-primary)] transition-colors relative"
              >
                <div className="h-full pl-3 pr-2 flex items-center justify-between gap-1">
                  <span className="flex items-center gap-1 truncate">
                    {selectionMode && (
                      <input
                        type="checkbox"
                        aria-label={t('selectVisibleFiles')}
                        checked={allVisibleSelected}
                        disabled={visibleEntries.length === 0}
                        ref={(input) => {
                          if (input) input.indeterminate = selectedEntries.length > 0 && !allVisibleSelected;
                        }}
                        onClick={(e) => e.stopPropagation()}
                        onChange={(e) => {
                          handlers.onFocusPane();
                          const paths = e.target.checked ? visibleEntries.map((item) => item.path) : [];
                          handlers.onSelectionChange(tab.id, paths, paths.length > 0 ? 0 : -1);
                        }}
                        className="mr-1 h-3.5 w-3.5 shrink-0 cursor-pointer accent-[var(--accent-solid)]"
                      />
                    )}
                    <span className="truncate">{t('colName')}</span>
                    {renderSortIcon('name')}
                  </span>
                  {visibleOptionalCols.length === 0 && (
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        const rect = e.currentTarget.getBoundingClientRect();
                        openColumnMenuAt(rect.right - 180, rect.bottom + 4);
                      }}
                      className="h-5 w-5 flex items-center justify-center rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] shrink-0"
                      title={t('columnsBtnTip')}
                    >
                      <Columns3 className="w-3 h-3" />
                    </button>
                  )}
                </div>
              </th>

              {visibleOptionalCols.map((col, idx) => {
                const meta = columnMeta[col];
                const leftCol: OptionalColumnKey | null = idx === 0 ? null : visibleOptionalCols[idx - 1];
                const isLastCol = idx === visibleOptionalCols.length - 1;
                const isResizing = resizingCol === col;

                return (
                  <th
                    key={col}
                    onClick={meta.sortKey ? () => handlers.onSortChange(tab.id, meta.sortKey!) : undefined}
                    style={{ height: `${headerHeight}px`, fontSize: `${headerFontSize}px` }}
                    className={`p-0 font-medium text-left relative transition-colors ${
                      meta.sortKey ? 'cursor-pointer hover:text-[var(--text-primary)]' : ''
                    }`}
                  >
                    {/* Left-edge column resize handle */}
                    <div
                      onMouseDown={(e) => handleColumnResizeStart(e, leftCol, col)}
                      onDoubleClick={handleResetColumnWidths}
                      onClick={(e) => e.stopPropagation()}
                      title={t('colResizeTip')}
                      className="group absolute left-0 top-0 bottom-0 w-2 -translate-x-1/2 cursor-col-resize z-20 flex items-center justify-center"
                    >
                      <span
                        className={`w-px h-3.5 rounded-full transition-colors ${
                          isResizing
                            ? 'bg-[var(--accent)] h-full w-0.5'
                            : 'bg-[var(--border-strong)]/60 group-hover:bg-[var(--accent)] group-hover:h-full'
                        }`}
                      />
                    </div>

                    <div
                      className={`h-full flex items-center justify-end gap-1 ${
                        isLastCol ? 'pl-2.5 pr-1.5' : 'px-2.5'
                      }`}
                    >
                      <span className="flex items-center justify-end gap-1 truncate">
                        <span className="truncate">{meta.label}</span>
                        {meta.sortKey && renderSortIcon(meta.sortKey)}
                      </span>

                      {isLastCol && (
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation();
                            const rect = e.currentTarget.getBoundingClientRect();
                            openColumnMenuAt(rect.right - 180, rect.bottom + 4);
                          }}
                          className="h-5 w-5 flex items-center justify-center rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] opacity-60 hover:opacity-100 shrink-0"
                          title={t('columnsBtnTip')}
                        >
                          <Columns3 className="w-3 h-3" />
                        </button>
                      )}
                    </div>
                  </th>
                );
              })}
            </tr>
          </thead>

          <tbody>
            {hasParent && (
              <tr
                style={{ height: `${rowHeight}px` }}
                onDoubleClick={() => handlers.onNavigate(tab.id, parentPath)}
                onDragOver={(e) => handlePaneDragOver(e, parentPath)}
                onDragLeave={() => setDropRowPath((cur) => (cur === parentPath ? null : cur))}
                onDrop={(e) => handleDropIntoDir(e, parentPath)}
                className={`cursor-pointer ${
                  dropRowPath === parentPath
                    ? 'bg-[var(--accent-soft)] ring-1 ring-inset ring-[var(--accent)]'
                    : 'hover:bg-[var(--bg-hover)] text-[var(--text-muted)]'
                }`}
              >
                <td className="py-0.5 pl-3 pr-2" colSpan={colCount}>
                  <div className="flex items-center gap-2 font-mono" style={{ fontSize: `${fontSize}px` }}>
                    <CornerLeftUp className="w-3.5 h-3.5 text-[var(--icon-folder)] shrink-0" />
                    <span className="font-semibold">..</span>
                    <span className="font-sans opacity-70" style={{ fontSize: `${Math.max(10, fontSize - 1)}px` }}>
                      {t('parentDirLabel')}
                    </span>
                  </div>
                </td>
              </tr>
            )}

            {topPad > 0 && (
              <tr style={{ height: `${topPad}px` }} aria-hidden="true">
                <td colSpan={colCount} />
              </tr>
            )}

            {windowEntries.map((entry, localIdx) => (
              <FileRow
                key={entry.path}
                entry={entry}
                index={startIdx + localIdx}
                paneActive={active}
                isSelected={selectedSet.has(entry.path)}
                selectionMode={selectionMode}
                isDropTarget={entry.isDir && dropRowPath === entry.path}
                showSize={columnConfig.visible.size}
                showPerms={columnConfig.visible.perms}
                showMtime={columnConfig.visible.mtime}
                fontSize={fontSize}
                rowHeight={rowHeight}
                rowHandlers={rowHandlers}
              />
            ))}

            {bottomPad > 0 && (
              <tr style={{ height: `${bottomPad}px` }} aria-hidden="true">
                <td colSpan={colCount} />
              </tr>
            )}
            {tab.loading && total === 0 && (
              <SkeletonRows rowHeight={rowHeight} optionalCols={visibleOptionalCols.length} />
            )}
            {!tab.loading && total === 0 && (
              <tr>
                <td colSpan={colCount} className="py-10 text-center text-[var(--text-muted)]">
                  {t('emptyDir')}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      {/* Compact Bottom Pane Status Bar */}
      <div className="h-6 px-2.5 bg-[var(--bg-surface)] border-t border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)] flex items-center justify-between gap-2 shrink-0 select-none">
        <div className="flex items-center gap-1.5 min-w-0 truncate">
          <span className="whitespace-nowrap">{t('itemsCount', { total: visibleEntries.length })}</span>
          {selectedEntries.length > 0 && (
            <>
              <span className="opacity-50">·</span>
              <span className="text-[var(--text-secondary)] truncate">
                {selectedFileStats.fileCount > 0
                  ? t('selectedWithSize', {
                      count: selectedEntries.length,
                      size: formatBytes(selectedFileStats.bytes),
                    })
                  : t('selectedCount', { count: selectedEntries.length })}
              </span>
            </>
          )}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {tab.filter && (
            <button
              type="button"
              onClick={() => handlers.onFilterChange(tab.id, '')}
              className="px-1.5 py-px rounded bg-[var(--accent-soft)] text-[var(--accent-text)] hover:opacity-85 flex items-center gap-1 text-[10px]"
              title={t('clearFilterTip')}
            >
              <span className="max-w-[90px] truncate">{tab.filter}</span>
              <X className="w-2.5 h-2.5" />
            </button>
          )}
          {tab.showHidden && (
            <span className="text-[10px] opacity-80 whitespace-nowrap">{t('showingHiddenTag')}</span>
          )}
          <span className="text-[10px] font-mono text-[var(--text-muted)] opacity-80 whitespace-nowrap">
            {isRemote ? 'SFTP' : t('localTabTitle')}
          </span>
        </div>
      </div>

      {/* Drop Target Overlay with Live Predicted Route */}
      {dragOver && !dropRowPath && (
        <div className="absolute inset-0 bg-[var(--accent-soft)] border-2 border-dashed border-[var(--accent)] flex items-center justify-center pointer-events-none z-20">
          <div className="px-4 py-3 rounded-lg bg-[var(--bg-popover)] border border-[var(--border-strong)] text-xs text-[var(--text-primary)] shadow-xl max-w-md text-center space-y-1.5">
            <div className="text-sm font-semibold">
              {t('dropTitleCopy')} {t('dropInto')}{' '}
              <span className="font-mono text-[var(--accent-text)]">
                {isRemote ? tab.title : t('localTabTitle')}:{tab.path}
              </span>
            </div>
            {predictedBadge && (
              <div className="flex items-center justify-center gap-1.5">
                <span className="text-[var(--text-muted)]">{t('predictedRoute')}:</span>
                <span className={`px-1.5 py-0.5 text-[11px] rounded border inline-flex items-center gap-1.5 ${predictedBadge.className}`}>
                  {predictedBadge.dotColor && (
                    <span className="w-1.5 h-1.5 rounded-full" style={{ backgroundColor: predictedBadge.dotColor }} />
                  )}
                  {t(predictedBadge.key)}
                </span>
              </div>
            )}
            <div className="text-[11px] text-[var(--text-muted)]">{t('dropFolderHint')}</div>
          </div>
        </div>
      )}

      {/* Column Customization Menu */}
      <Presence variant="menu">
        {colMenu && (
          <div
            style={{ left: colMenu.x, top: colMenu.y }}
            onClick={(e) => e.stopPropagation()}
            className="fixed z-50 w-48 py-1 rounded-lg bg-[var(--bg-popover)] border border-[var(--border-strong)] shadow-2xl text-xs text-[var(--text-primary)]"
          >
            <div className="px-3 py-1 text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
              {t('columnsMenuTitle')}
            </div>
            <div className="px-3 py-1 flex items-center justify-between text-[var(--text-muted)] opacity-60 cursor-default">
              <span>{t('colName')}</span>
              <Check className="w-3.5 h-3.5" />
            </div>
            {OPTIONAL_COLUMN_ORDER.map((col) => {
              const checked = columnConfig.visible[col];
              return (
                <button
                  key={col}
                  type="button"
                  onClick={() => toggleColumnVisibility(col)}
                  className="w-full px-3 py-1.5 text-left hover:bg-[var(--bg-hover)] flex items-center justify-between"
                >
                  <span>{columnMeta[col].label}</span>
                  {checked && <Check className="w-3.5 h-3.5 text-[var(--accent-text)]" />}
                </button>
              );
            })}
            <div className="my-1 border-t border-[var(--border-subtle)]" />
            <button
              type="button"
              onClick={() => {
                handleResetColumnWidths();
                setColMenu(null);
              }}
              className="w-full px-3 py-1.5 text-left hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] flex items-center gap-2"
            >
              <RotateCcw className="w-3.5 h-3.5 text-[var(--text-muted)]" />
              <span>{t('columnsResetWidths')}</span>
            </button>
          </div>
        )}
      </Presence>

      {/* Floating Context Menu */}
      <Presence variant="menu">
        {ctxMenu && (() => {
          const archiveTarget =
            ctxMenu.entry && !ctxMenu.entry.isDir && selectedEntries.length <= 1 ? ctxMenu.entry : null;
          const parsedArchive = archiveTarget ? parseArchiveName(archiveTarget.name) : null;
          const compressTargets = selectedEntries.length > 0 ? selectedEntries : ctxMenu.entry ? [ctxMenu.entry] : [];
          return (
          <div
            ref={ctxMenuRef}
            style={{ left: ctxMenu.x, top: ctxMenu.y }}
            onClick={(e) => e.stopPropagation()}
            className="fixed z-50 w-60 max-h-[calc(100vh-16px)] overflow-y-auto p-1 rounded-lg bg-[var(--bg-popover)] border border-[var(--border-strong)] shadow-2xl text-xs text-[var(--text-primary)]"
          >
            {ctxMenu.entry?.isDir && (
              <button
                onClick={() => {
                  handlers.onNavigate(tab.id, ctxMenu.entry!.path);
                  setCtxMenu(null);
                }}
                className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
              >
                <Folder className="w-3.5 h-3.5 text-[var(--icon-folder)] shrink-0" />
                <span>{t('ctxOpen')}</span>
              </button>
            )}
  
            {selectedEntries.length > 0 && (
              <button
                type="button"
                onClick={() => {
                  handlers.onCopyEntries(tab, selectedEntries);
                  setCtxMenu(null);
                }}
                className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
              >
                <Copy className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                <span>{t('ctxCopyEntries')}</span>
                <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">Ctrl+C</span>
              </button>
            )}
            <button
              type="button"
              disabled={clipboardEndpoint !== tab.endpointId}
              onClick={() => {
                handlers.onPasteEntries(tab, ctxMenu.entry?.isDir ? ctxMenu.entry.path : tab.path);
                setCtxMenu(null);
              }}
              className="w-full px-2.5 py-1.5 rounded-md text-left enabled:hover:bg-[var(--bg-hover)] disabled:opacity-40 flex items-center gap-2"
            >
              <ClipboardPaste className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
              <span>{t(ctxMenu.entry?.isDir ? 'ctxPasteIntoFolder' : 'ctxPasteEntries')}</span>
              {!ctxMenu.entry?.isDir && <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">Ctrl+V</span>}
            </button>
  
            {selectedEntries.length > 0 && (
              <>
                <button
                  onClick={() => {
                    handlers.onTransferToOpposite(tab, selectedEntries, 'copy');
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <ArrowRightLeft className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxCopyToOther')}</span>
                  <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">F5</span>
                </button>
                {tab.endpointId.startsWith('sftp:') && selectedEntries.every((entry) => !entry.isDir && !entry.isSymlink) && (
                  <button
                    onClick={() => {
                      handlers.onDownloadSnapshot(tab, selectedEntries);
                      setCtxMenu(null);
                    }}
                    className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                  >
                    <Download className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                    <span>{t('ctxDownloadSnapshot')}</span>
                  </button>
                )}
                <button
                  onClick={() => {
                    handlers.onTransferToOpposite(tab, selectedEntries, 'move');
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <ArrowRightLeft className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxMoveToOther')}</span>
                  <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">F6</span>
                </button>
              </>
            )}
  
            {ctxMenu.entry && !ctxMenu.entry.isDir && (
              <>
                <button
                  onClick={() => {
                    handlers.onLiveView(tab, ctxMenu.entry!);
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <Eye className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxLiveView')}</span>
                </button>
                <button
                  onClick={() => {
                    handlers.onEditFile(tab, ctxMenu.entry!);
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <FileCode2 className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxEditLocal')}</span>
                  <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">F4</span>
                </button>
                <button
                  onClick={() => {
                    handlers.onOpenWith(tab, ctxMenu.entry!);
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <AppWindow className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxOpenWith')}</span>
                </button>
              </>
            )}
  
            {(parsedArchive || compressTargets.length > 0) && (
              <>
                <div className="my-1 border-t border-[var(--border-subtle)]" />
                {parsedArchive && archiveTarget && (
                  <>
                    <button
                      type="button"
                      onClick={() => {
                        handlers.onExtract(tab, archiveTarget, false);
                        setCtxMenu(null);
                      }}
                      className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                    >
                      <PackageOpen className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                      <span>{t('ctxExtractHere')}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        handlers.onExtract(tab, archiveTarget, true);
                        setCtxMenu(null);
                      }}
                      title={t('ctxExtractToFolder', { name: parsedArchive.stem })}
                      className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                    >
                      <PackageOpen className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                      <span className="truncate">{t('ctxExtractToFolder', { name: parsedArchive.stem })}</span>
                    </button>
                  </>
                )}
                {compressTargets.length > 0 && (
                  <button
                    type="button"
                    onClick={() => {
                      handlers.onCompress(tab, compressTargets);
                      setCtxMenu(null);
                    }}
                    className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                  >
                    <Archive className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                    <span>{t('ctxCompress')}</span>
                  </button>
                )}
              </>
            )}
  
            {ctxMenu.entry && (
              <>
                <div className="my-1 border-t border-[var(--border-subtle)]" />
                <button
                  onClick={() => {
                    handlers.onCopyPath(ctxMenu.entry!.path);
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <Copy className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxCopyPath')}</span>
                </button>
                <button
                  onClick={() => {
                    handlers.onRename(tab, ctxMenu.entry!);
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
                >
                  <Pencil className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                  <span>{t('ctxRename')}</span>
                  <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">F2</span>
                </button>
                <button
                  onClick={() => {
                    handlers.onRemove(tab, selectedEntries.length > 0 ? selectedEntries : [ctxMenu.entry!]);
                    setCtxMenu(null);
                  }}
                  className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] text-[var(--status-danger)] flex items-center gap-2"
                >
                  <Trash2 className="w-3.5 h-3.5 shrink-0" />
                  <span>{t('ctxDelete')}</span>
                  <span className="ml-auto text-[10px] font-mono opacity-75">Del</span>
                </button>
              </>
            )}
  
            {hasEntryOrSelectionActions && <div className="my-1 border-t border-[var(--border-subtle)]" />}
  
            <button
              onClick={() => {
                handlers.onCreateFile(tab);
                setCtxMenu(null);
              }}
              className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
            >
              <FilePlus className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
              <span>{t('ctxNewFile')}</span>
            </button>
            <button
              onClick={() => {
                handlers.onMkdir(tab);
                setCtxMenu(null);
              }}
              className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
            >
              <FolderPlus className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
              <span>{t('ctxNewFolder')}</span>
              <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">F7</span>
            </button>
            <div className="my-1 border-t border-[var(--border-subtle)]" />
            <button
              onClick={() => {
                handlers.onSelectionChange(
                  tab.id,
                  visibleEntries.map((e) => e.path),
                  visibleEntries.length > 0 ? 0 : -1,
                );
                setCtxMenu(null);
              }}
              className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
            >
              <span className="w-3.5 text-center font-mono text-[10px] text-[var(--text-muted)] shrink-0">A</span>
              <span>{t('ctxSelectAll')}</span>
              <span className="ml-auto text-[10px] font-mono text-[var(--text-muted)]">Ctrl+A</span>
            </button>
            <button
              onClick={() => {
                handlers.onRefresh(tab.id);
                setCtxMenu(null);
              }}
              className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center gap-2"
            >
              <RefreshCw className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
              <span>{t('ctxRefresh')}</span>
            </button>
          </div>
          );
        })()}
      </Presence>
    </div>
  );
};

export const FilePane = React.memo(FilePaneInner);
