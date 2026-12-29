import React, { Suspense, lazy, useCallback, useEffect, useRef, useState } from 'react';
import {
  AlertCircle,
  ArrowDownToLine,
  ArrowLeft,
  Check,
  Copy,
  Eye,
  FileCode2,
  Maximize2,
  Minimize2,
  Pause,
  Play,
  RefreshCw,
  WrapText,
  X,
} from 'lucide-react';
import { api } from '../api/bridge';
import type { Entry, PaneTab } from '../types/models';
import { formatBytes } from '../utils/format';
import {
  clampFloatingRect,
  defaultFloatingRect,
  moveFloatingRect,
  resizeFloatingRect,
  type FloatingRect,
  type ResizeEdge,
} from '../utils/floatingWindow';
import { applyLiveViewChunk, type LiveViewTextState } from '../utils/liveViewText';
import {
  DOCUMENT_SNAPSHOT_MAX_BYTES,
  MARKDOWN_RENDER_MAX_BYTES,
  flushPendingSnapshot,
  isMarkdownFileName,
  receiveLiveSnapshot,
  type SelectionRefreshState,
} from '../utils/liveViewMarkdown';
import { getStoredPref, setStoredPref } from '../utils/storage';
import { useI18n } from '../i18n';

const MarkdownView = lazy(() =>
  import('./MarkdownView').then((m) => ({ default: m.MarkdownView })),
);

const INITIAL_TAIL_WINDOW_BYTES = 128 * 1024;
const POLL_TAIL_CHUNK_BYTES = 256 * 1024;
const MAX_TAIL_BUFFER_CHARS = 512 * 1024;
const PERIODIC_HASH_INTERVAL_MS = 10_000;
const RECT_STORAGE_SUFFIX = 'liveview-rect';

type ReadMode = 'tail' | 'document';
type ViewMode = 'preview' | 'raw';

interface ViewerSnapshot {
  text: string;
  truncated: boolean;
  size: number;
  binary: boolean;
  verifyMode?: string;
}

function loadInitialRect(): FloatingRect {
  const viewW = window.innerWidth;
  const viewH = window.innerHeight;
  try {
    const raw = getStoredPref(RECT_STORAGE_SUFFIX);
    if (raw) {
      const parsed = JSON.parse(raw) as Partial<FloatingRect>;
      if (
        typeof parsed.x === 'number' &&
        typeof parsed.y === 'number' &&
        typeof parsed.w === 'number' &&
        typeof parsed.h === 'number' &&
        Number.isFinite(parsed.x) &&
        Number.isFinite(parsed.y) &&
        Number.isFinite(parsed.w) &&
        Number.isFinite(parsed.h)
      ) {
        return clampFloatingRect(
          { x: parsed.x, y: parsed.y, w: parsed.w, h: parsed.h },
          viewW,
          viewH,
        );
      }
    }
  } catch {
    // Fall back to default centered geometry.
  }
  return defaultFloatingRect(viewW, viewH);
}

const RESIZE_HANDLES: ReadonlyArray<{ edge: ResizeEdge; className: string }> = [
  { edge: 'n', className: 'top-0 left-2 right-2 h-1.5 cursor-ns-resize' },
  { edge: 's', className: 'bottom-0 left-2 right-2 h-1.5 cursor-ns-resize' },
  { edge: 'w', className: 'top-2 bottom-2 left-0 w-1.5 cursor-ew-resize' },
  { edge: 'e', className: 'top-2 bottom-2 right-0 w-1.5 cursor-ew-resize' },
  { edge: 'nw', className: 'top-0 left-0 w-3 h-3 cursor-nwse-resize' },
  { edge: 'ne', className: 'top-0 right-0 w-3 h-3 cursor-nesw-resize' },
  { edge: 'sw', className: 'bottom-0 left-0 w-3 h-3 cursor-nesw-resize' },
  { edge: 'se', className: 'bottom-0 right-0 w-3.5 h-3.5 cursor-nwse-resize' },
];

function fileNameFromPath(p: string): string {
  const cleaned = p.replace(/\/+$/, '');
  const idx = cleaned.lastIndexOf('/');
  return idx >= 0 ? cleaned.slice(idx + 1) : cleaned;
}

interface LiveViewModalProps {
  tab: PaneTab;
  entry: Entry;
  onClose: () => void;
  onOpenInEditor: (tab: PaneTab, entry: Entry) => void;
}

export const LiveViewModal: React.FC<LiveViewModalProps> = React.memo(({
  tab,
  entry,
  onClose,
  onOpenInEditor,
}) => {
  const { t } = useI18n();
  const containerRef = useRef<HTMLDivElement>(null);
  const contentScrollRef = useRef<HTMLDivElement>(null);
  const contentInnerRef = useRef<HTMLDivElement>(null);

  // Allow following relative Markdown links inside LiveView with a simple history stack.
  const [pathStack, setPathStack] = useState<string[]>([entry.path]);
  useEffect(() => {
    setPathStack([entry.path]);
  }, [entry.path, tab.endpointId]);

  const currentPath = pathStack[pathStack.length - 1] ?? entry.path;
  const currentName = fileNameFromPath(currentPath);
  const isMarkdown = isMarkdownFileName(currentName);

  const [readMode, setReadMode] = useState<ReadMode>(() => (isMarkdown ? 'document' : 'tail'));
  const [viewMode, setViewMode] = useState<ViewMode>(() => (isMarkdown ? 'preview' : 'raw'));
  const [wordWrap, setWordWrap] = useState<boolean>(true);

  useEffect(() => {
    const md = isMarkdownFileName(fileNameFromPath(currentPath));
    setReadMode(md ? 'document' : 'tail');
    setViewMode(md ? 'preview' : 'raw');
  }, [currentPath]);

  const offsetRef = useRef<number>(-1);
  const tailAccumRef = useRef<LiveViewTextState>({ text: '', pendingCR: false, truncated: false });
  const docRevisionRef = useRef<string>('');
  const lastVerifiedMonoRef = useRef<number>(0);
  const inFlightRef = useRef<boolean>(false);
  const interactingRef = useRef<boolean>(false);
  const cleanupInteractionRef = useRef<(() => void) | null>(null);

  const rectRef = useRef<FloatingRect | null>(null);
  if (rectRef.current === null) {
    rectRef.current = loadInitialRect();
  }
  const [, setRect] = useState<FloatingRect>(rectRef.current);
  const [maximized, setMaximized] = useState(false);

  const [snapState, setSnapState] = useState<SelectionRefreshState<ViewerSnapshot>>({
    displayed: { text: '', truncated: false, size: entry.size, binary: false },
    pending: null,
    pendingCount: 0,
  });
  const [error, setError] = useState('');
  const [copyFeedback, setCopyFeedback] = useState<string>('');
  const [copyError, setCopyError] = useState<string>('');
  const [loading, setLoading] = useState(true);
  const [paused, setPaused] = useState(false);
  const [autoScroll, setAutoScroll] = useState(() => !isMarkdown);
  const [intervalMs, setIntervalMs] = useState<number>(2000);
  const [hasActiveSelection, setHasActiveSelection] = useState(false);
  const hasSelectionRef = useRef(false);
  const [ctxMenu, setCtxMenu] = useState<{ x: number; y: number; selectedText: string } | null>(null);

  const displayed = snapState.displayed;
  const tooLargeForMarkdown =
    readMode === 'document' &&
    isMarkdown &&
    (displayed.size > MARKDOWN_RENDER_MAX_BYTES || displayed.text.length > MARKDOWN_RENDER_MAX_BYTES);
  const effectiveViewMode: ViewMode =
    viewMode === 'preview' && isMarkdown && readMode === 'document' && !tooLargeForMarkdown
      ? 'preview'
      : 'raw';

  const persistRect = useCallback((next: FloatingRect) => {
    try {
      setStoredPref(RECT_STORAGE_SUFFIX, JSON.stringify(next));
    } catch {
      // Ignore storage quota errors.
    }
  }, []);

  const applyRectToDOM = useCallback((next: FloatingRect, withSize: boolean) => {
    const el = containerRef.current;
    if (!el) return;
    el.style.transform = `translate3d(${next.x}px, ${next.y}px, 0)`;
    if (withSize) {
      el.style.width = `${next.w}px`;
      el.style.height = `${next.h}px`;
    }
  }, []);

  useEffect(() => () => cleanupInteractionRef.current?.(), []);

  useEffect(() => {
    const onResize = () => {
      const clamped = clampFloatingRect(rectRef.current!, window.innerWidth, window.innerHeight);
      rectRef.current = clamped;
      setRect(clamped);
      persistRect(clamped);
    };
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, [persistRect]);

  const getSelectionInViewer = useCallback((): string => {
    const root = contentInnerRef.current;
    if (!root) return '';
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) return '';
    const anchorIn = sel.anchorNode ? root.contains(sel.anchorNode) : false;
    const focusIn = sel.focusNode ? root.contains(sel.focusNode) : false;
    if (!anchorIn && !focusIn) return '';
    return sel.toString();
  }, []);

  const syncSelectionState = useCallback(() => {
    const active = getSelectionInViewer().length > 0;
    const wasActive = hasSelectionRef.current;
    hasSelectionRef.current = active;
    setHasActiveSelection(active);
    if (wasActive && !active) {
      setSnapState((prev) => flushPendingSnapshot(prev));
    }
  }, [getSelectionInViewer]);

  useEffect(() => {
    const onSelChange = () => syncSelectionState();
    const onMouseUp = () => syncSelectionState();
    const onWindowClick = () => setCtxMenu(null);
    document.addEventListener('selectionchange', onSelChange);
    window.addEventListener('mouseup', onMouseUp);
    window.addEventListener('click', onWindowClick);
    return () => {
      document.removeEventListener('selectionchange', onSelChange);
      window.removeEventListener('mouseup', onMouseUp);
      window.removeEventListener('click', onWindowClick);
    };
  }, [syncSelectionState]);

  const pushSnapshot = useCallback((next: ViewerSnapshot, forceApply = false) => {
    const hold = !forceApply && hasSelectionRef.current;
    setSnapState((prev) => receiveLiveSnapshot(prev, next, hold));
  }, []);

  const pollOnce = useCallback(
    async (forceReset = false) => {
      if (inFlightRef.current || (!forceReset && interactingRef.current)) return;
      inFlightRef.current = true;
      try {
        if (readMode === 'document') {
          const nowMono = performance.now();
          let verifyMode: 'stat' | 'periodic' | 'force' = 'stat';
          if (forceReset) {
            verifyMode = 'force';
          } else if (nowMono - lastVerifiedMonoRef.current >= PERIODIC_HASH_INTERVAL_MS) {
            verifyMode = 'periodic';
          }
          const knownRev = forceReset ? '' : docRevisionRef.current;
          const doc = await api.readFileDocument(
            tab.endpointId,
            currentPath,
            knownRev,
            DOCUMENT_SNAPSHOT_MAX_BYTES,
            verifyMode,
          );
          if (verifyMode !== 'stat' || !doc.unchanged) {
            lastVerifiedMonoRef.current = performance.now();
          }
          if (doc.revision) {
            docRevisionRef.current = doc.revision;
          }
          setError('');
          if (!doc.unchanged) {
            pushSnapshot(
              {
                text: doc.binary ? '' : doc.content,
                truncated: doc.truncated,
                size: doc.size,
                binary: doc.binary,
                verifyMode: doc.verifyMode,
              },
              forceReset,
            );
          }
          return;
        }

        // Append-only tail mode
        const fromOffset = forceReset ? -1 : offsetRef.current;
        const limit = fromOffset < 0 ? INITIAL_TAIL_WINDOW_BYTES : POLL_TAIL_CHUNK_BYTES;
        const chunk = await api.readFileTail(tab.endpointId, currentPath, fromOffset, limit);
        offsetRef.current = chunk.offset;
        setError('');
        if (chunk.binary) {
          tailAccumRef.current = { text: '', pendingCR: false, truncated: false };
          pushSnapshot(
            { text: '', truncated: false, size: chunk.size, binary: true },
            forceReset,
          );
          return;
        }
        if (chunk.reset || chunk.content.length > 0 || forceReset) {
          const nextTail = applyLiveViewChunk(
            tailAccumRef.current,
            chunk.content,
            chunk.reset || forceReset,
            chunk.truncated,
            MAX_TAIL_BUFFER_CHARS,
          );
          tailAccumRef.current = nextTail;
          pushSnapshot(
            {
              text: nextTail.text,
              truncated: nextTail.truncated,
              size: chunk.size,
              binary: false,
            },
            forceReset,
          );
        }
      } catch (err) {
        setError(t('liveViewError', { err: String(err) }));
      } finally {
        inFlightRef.current = false;
        setLoading(false);
      }
    },
    [currentPath, pushSnapshot, readMode, t, tab.endpointId],
  );

  useEffect(() => {
    offsetRef.current = -1;
    docRevisionRef.current = '';
    lastVerifiedMonoRef.current = performance.now();
    tailAccumRef.current = { text: '', pendingCR: false, truncated: false };
    setAutoScroll(readMode === 'tail');
    setLoading(true);
    setSnapState({
      displayed: { text: '', truncated: false, size: entry.size, binary: false },
      pending: null,
      pendingCount: 0,
    });
    void pollOnce(true);
  }, [currentPath, entry.size, pollOnce, readMode]);

  useEffect(() => {
    if (paused || displayed.binary) return;
    const timer = window.setInterval(() => {
      void pollOnce(false);
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [displayed.binary, intervalMs, paused, pollOnce]);

  useEffect(() => {
    if (!autoScroll || !contentScrollRef.current || hasSelectionRef.current) return;
    contentScrollRef.current.scrollTop = contentScrollRef.current.scrollHeight;
  }, [autoScroll, displayed.text]);

  const performCopy = useCallback(
    async (text: string, label?: string) => {
      setCopyError('');
      try {
        await api.copyText(text);
        setCopyFeedback(label ?? t('liveViewCopied'));
        window.setTimeout(() => setCopyFeedback(''), 1600);
      } catch (err) {
        setCopyError(t('liveViewCopyFailed', { err: String(err) }));
      }
    },
    [t],
  );

  const handleCopyPlainText = useCallback(async () => {
    const text =
      effectiveViewMode === 'preview' && contentInnerRef.current
        ? contentInnerRef.current.innerText
        : displayed.text;
    await performCopy(text, t('liveViewCopied'));
  }, [displayed.text, effectiveViewMode, performCopy, t]);

  const selectAllViewerContent = useCallback(() => {
    const el = contentInnerRef.current;
    if (!el) return;
    const sel = window.getSelection();
    if (!sel) return;
    const range = document.createRange();
    range.selectNodeContents(el);
    sel.removeAllRanges();
    sel.addRange(range);
    syncSelectionState();
  }, [syncSelectionState]);

  const handleKeyDownCapture = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') {
      e.stopPropagation();
      if (ctxMenu) {
        setCtxMenu(null);
      } else {
        onClose();
      }
      return;
    }
    const mod = e.ctrlKey || e.metaKey;
    const k = e.key.toLowerCase();
    if (mod && k === 'a') {
      e.preventDefault();
      e.stopPropagation();
      selectAllViewerContent();
      return;
    }
    if (mod && k === 'c') {
      const selected = getSelectionInViewer();
      if (selected.length > 0) {
        e.preventDefault();
        e.stopPropagation();
        void performCopy(selected, t('liveViewCopied'));
      }
    }
  };

  const beginPointerInteraction = (
    e: React.PointerEvent<HTMLDivElement>,
    withSize: boolean,
    computeNext: (startRect: FloatingRect, dx: number, dy: number, viewW: number, viewH: number) => FloatingRect,
  ) => {
    cleanupInteractionRef.current?.();
    const captureEl = e.currentTarget;
    const pointerId = e.pointerId;
    try {
      captureEl.setPointerCapture(pointerId);
    } catch {
      // Ignore synthetic events without an active pointer.
    }
    const startX = e.clientX;
    const startY = e.clientY;
    const startRect = rectRef.current!;
    const viewW = window.innerWidth;
    const viewH = window.innerHeight;
    let latestRect = startRect;
    let rafId: number | null = null;
    let dirty = false;

    interactingRef.current = true;
    const prevBodySelect = document.body.style.userSelect;
    document.body.style.userSelect = 'none';
    if (contentScrollRef.current) {
      contentScrollRef.current.style.pointerEvents = 'none';
    }

    const flush = () => {
      rafId = null;
      if (!dirty) return;
      dirty = false;
      applyRectToDOM(latestRect, withSize);
    };

    const onMove = (ev: PointerEvent) => {
      latestRect = computeNext(startRect, ev.clientX - startX, ev.clientY - startY, viewW, viewH);
      rectRef.current = latestRect;
      dirty = true;
      if (rafId === null) {
        rafId = window.requestAnimationFrame(flush);
      }
    };

    const finish = (commitState: boolean) => {
      if (rafId !== null) {
        window.cancelAnimationFrame(rafId);
        rafId = null;
      }
      interactingRef.current = false;
      document.body.style.userSelect = prevBodySelect;
      if (contentScrollRef.current) {
        contentScrollRef.current.style.pointerEvents = '';
      }
      try {
        if (captureEl.hasPointerCapture(pointerId)) {
          captureEl.releasePointerCapture(pointerId);
        }
      } catch {
        // Ignore if element is already detached.
      }
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      window.removeEventListener('pointercancel', onUp);
      cleanupInteractionRef.current = null;

      if (commitState) {
        applyRectToDOM(latestRect, withSize);
        rectRef.current = latestRect;
        setRect(latestRect);
        persistRect(latestRect);
      }
    };

    const onUp = () => finish(true);

    cleanupInteractionRef.current = () => finish(false);
    window.addEventListener('pointermove', onMove, { passive: true });
    window.addEventListener('pointerup', onUp);
    window.addEventListener('pointercancel', onUp);
  };

  const startDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 || maximized) return;
    if ((e.target as HTMLElement).closest('button, select, input, a')) return;
    e.preventDefault();
    beginPointerInteraction(e, false, moveFloatingRect);
  };

  const startResize = (edge: ResizeEdge) => (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 || maximized) return;
    e.preventDefault();
    e.stopPropagation();
    beginPointerInteraction(e, true, (startRect, dx, dy, viewW, viewH) =>
      resizeFloatingRect(startRect, edge, dx, dy, viewW, viewH),
    );
  };

  const handleScroll = () => {
    const el = contentScrollRef.current;
    if (!el) return;
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 36;
    if (!nearBottom && autoScroll) {
      setAutoScroll(false);
    } else if (nearBottom && !autoScroll && readMode === 'tail') {
      setAutoScroll(true);
    }
  };

  const handleOpenRelativeDoc = useCallback((targetPath: string) => {
    setPathStack((prev) => (prev[prev.length - 1] === targetPath ? prev : [...prev, targetPath]));
  }, []);

  const liveRect = rectRef.current!;
  const windowStyle: React.CSSProperties = maximized
    ? {
        left: 0,
        top: 0,
        transform: 'translate3d(12px, 12px, 0)',
        width: 'calc(100vw - 24px)',
        height: 'calc(100vh - 24px)',
        contain: 'layout style',
      }
    : {
        left: 0,
        top: 0,
        transform: `translate3d(${liveRect.x}px, ${liveRect.y}px, 0)`,
        width: liveRect.w,
        height: liveRect.h,
        willChange: 'transform',
        backfaceVisibility: 'hidden',
        contain: 'layout style',
      };

  const activeEntryForEditor: Entry =
    currentPath === entry.path
      ? entry
      : { ...entry, path: currentPath, name: currentName, size: displayed.size };

  return (
    <div
      ref={containerRef}
      data-floating-window="live-view"
      tabIndex={-1}
      onKeyDownCapture={handleKeyDownCapture}
      style={windowStyle}
      className="fixed z-50 flex flex-col bg-[var(--bg-canvas)] border border-[var(--border-strong)] rounded-xl shadow-[0_18px_42px_rgba(0,0,0,0.42)] text-[var(--text-primary)] overflow-hidden focus:outline-none"
    >
      {/* Clean Single-Row Draggable Header */}
      <div
        onPointerDown={startDrag}
        onDoubleClick={(e) => {
          if ((e.target as HTMLElement).closest('button, select, input, a')) return;
          setMaximized((m) => !m);
        }}
        className={`flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5 px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] ${
          maximized ? 'cursor-default' : 'cursor-move'
        } select-none`}
      >
        <div className="flex items-center gap-2 min-w-0 flex-1">
          {pathStack.length > 1 && (
            <button
              type="button"
              onClick={() => setPathStack((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev))}
              className="h-6 w-6 rounded-md flex items-center justify-center text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] shrink-0"
              title={t('backTip')}
            >
              <ArrowLeft className="w-3.5 h-3.5" />
            </button>
          )}
          <span
            className="w-2 h-2 rounded-full shrink-0"
            style={{ backgroundColor: paused ? 'var(--text-muted)' : 'var(--status-ok)' }}
            title={paused ? t('liveViewPaused') : t('liveViewLive')}
          />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <span className="text-[12px] font-semibold truncate">{currentName}</span>
              <span className="text-[11px] font-mono tabular-nums text-[var(--text-muted)] shrink-0">
                {formatBytes(displayed.size)}
              </span>
            </div>
            <div className="text-[10px] font-mono text-[var(--text-muted)] truncate">
              {tab.title}:{currentPath}
            </div>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-1 shrink-0">
          {isMarkdown && (
            <div className="inline-flex p-0.5 rounded-md bg-[var(--bg-elevated)] border border-[var(--border-subtle)] mr-0.5">
              <button
                type="button"
                disabled={tooLargeForMarkdown}
                onClick={() => {
                  setReadMode('document');
                  setViewMode('preview');
                }}
                className={`h-5 px-2 rounded text-[11px] transition-colors disabled:opacity-40 ${
                  effectiveViewMode === 'preview'
                    ? 'bg-[var(--bg-canvas)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                }`}
              >
                {t('liveViewPreview')}
              </button>
              <button
                type="button"
                onClick={() => setViewMode('raw')}
                className={`h-5 px-2 rounded text-[11px] transition-colors ${
                  effectiveViewMode === 'raw'
                    ? 'bg-[var(--bg-canvas)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                }`}
              >
                {t('liveViewSource')}
              </button>
            </div>
          )}

          {effectiveViewMode === 'raw' && (
            <button
              type="button"
              onClick={() => setWordWrap((w) => !w)}
              className={`h-6 px-1.5 rounded-md border text-[11px] flex items-center gap-1 transition-colors ${
                wordWrap
                  ? 'border-[var(--accent-border)] bg-[var(--accent-soft)] text-[var(--accent-text)]'
                  : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] hover:text-[var(--text-primary)]'
              }`}
              title={t('liveViewWordWrap')}
            >
              <WrapText className="w-3 h-3" />
            </button>
          )}

          <select
            value={intervalMs}
            onChange={(e) => setIntervalMs(Number(e.target.value))}
            className="h-6 px-1.5 rounded-md bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)] focus:outline-none"
            aria-label={t('liveViewTitle')}
          >
            <option value={1000}>1s</option>
            <option value={2000}>2s</option>
            <option value={5000}>5s</option>
          </select>

          <button
            type="button"
            onClick={() => setPaused((p) => !p)}
            className="h-6 px-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] flex items-center gap-1"
            title={paused ? t('liveViewLive') : t('liveViewPaused')}
          >
            {paused ? <Play className="w-3 h-3" /> : <Pause className="w-3 h-3" />}
          </button>

          <button
            type="button"
            onClick={() => {
              setSnapState((prev) => flushPendingSnapshot(prev));
              void pollOnce(true);
            }}
            className="h-6 px-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] flex items-center gap-1"
            title={t('liveViewRefreshNow')}
          >
            <RefreshCw className="w-3 h-3" />
          </button>

          <button
            type="button"
            onClick={() => {
              setAutoScroll((prev) => {
                const next = !prev;
                if (next && contentScrollRef.current) {
                  contentScrollRef.current.scrollTop = contentScrollRef.current.scrollHeight;
                }
                return next;
              });
            }}
            className={`h-6 px-2 rounded-md border text-[11px] flex items-center gap-1 transition-colors ${
              autoScroll
                ? 'border-[var(--accent-border)] bg-[var(--accent-soft)] text-[var(--accent-text)]'
                : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] hover:text-[var(--text-primary)]'
            }`}
            title={t('liveViewFollow')}
          >
            <ArrowDownToLine className="w-3 h-3" />
          </button>

          <button
            type="button"
            onClick={() => void performCopy(displayed.text, t('liveViewCopied'))}
            disabled={!displayed.text}
            className="h-6 px-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] disabled:opacity-40 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] flex items-center gap-1"
            title={effectiveViewMode === 'preview' ? t('liveViewCopyMarkdown') : t('liveViewCopyAll')}
          >
            {copyFeedback ? (
              <Check className="w-3 h-3 text-[var(--status-ok)]" />
            ) : (
              <Copy className="w-3 h-3" />
            )}
            <span>
              {copyFeedback || (effectiveViewMode === 'preview' ? t('liveViewCopyMarkdown') : t('liveViewCopyAll'))}
            </span>
          </button>

          {effectiveViewMode === 'preview' && (
            <button
              type="button"
              onClick={() => void handleCopyPlainText()}
              disabled={!displayed.text}
              className="h-6 px-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] disabled:opacity-40 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
              title={t('liveViewCopyPlain')}
            >
              {t('liveViewCopyPlain')}
            </button>
          )}

          <button
            type="button"
            onClick={() => {
              onClose();
              onOpenInEditor(tab, activeEntryForEditor);
            }}
            className="h-6 px-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] flex items-center gap-1"
            title={t('liveViewOpenEditor')}
          >
            <FileCode2 className="w-3 h-3 text-[var(--text-muted)]" />
            <span>{t('liveViewOpenEditor')}</span>
          </button>

          <button
            type="button"
            onClick={() => setMaximized((m) => !m)}
            className="p-1 rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
            title={maximized ? t('liveViewRestore') : t('liveViewMaximize')}
            aria-label={maximized ? t('liveViewRestore') : t('liveViewMaximize')}
          >
            {maximized ? <Minimize2 className="w-3.5 h-3.5" /> : <Maximize2 className="w-3.5 h-3.5" />}
          </button>
          <button
            type="button"
            onClick={onClose}
            className="p-1 rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
            aria-label={t('syncClose')}
          >
            <X className="w-4 h-4" />
          </button>
        </div>
      </div>

      {/* Contextual Notice Banners */}
      {(error || copyError) && (
        <div className="px-3.5 py-1.5 text-[11px] border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--status-danger)] flex items-center gap-2">
          <AlertCircle className="w-3.5 h-3.5 shrink-0" />
          <span className="truncate">{error || copyError}</span>
        </div>
      )}

      {hasActiveSelection && snapState.pendingCount > 0 && (
        <div className="px-3.5 py-1.5 text-[11px] border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-secondary)] flex items-center justify-between gap-2 select-none">
          <span>{t('liveViewSelectionPaused', { count: snapState.pendingCount })}</span>
          <button
            type="button"
            onClick={() => setSnapState((prev) => flushPendingSnapshot(prev))}
            className="px-2 py-0.5 rounded-md bg-[var(--bg-elevated)] hover:opacity-90 border border-[var(--border-subtle)] text-[11px] text-[var(--text-primary)]"
          >
            {t('liveViewApplyPending')}
          </button>
        </div>
      )}

      {tooLargeForMarkdown && (
        <div className="px-3.5 py-1.5 text-[11px] border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-muted)] select-none">
          {t('liveViewMarkdownTooLarge')}
        </div>
      )}

      {displayed.truncated && !tooLargeForMarkdown && (
        <div className="px-3.5 py-1.5 text-[11px] border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-muted)] select-none">
          {t('liveViewTruncatedHint')}
        </div>
      )}

      {/* Main Scrollable Content Area (focusable, selectable, right-click copy) */}
      <div
        ref={contentScrollRef}
        tabIndex={0}
        onScroll={handleScroll}
        onContextMenu={(e) => {
          e.preventDefault();
          e.stopPropagation();
          const selectedText = getSelectionInViewer();
          setCtxMenu({ x: e.clientX, y: e.clientY, selectedText });
        }}
        style={{ contain: 'layout style paint' }}
        className="flex-1 overflow-auto bg-[var(--bg-canvas)] text-[var(--text-primary)] select-text focus:outline-none"
      >
        <div ref={contentInnerRef} className={effectiveViewMode === 'preview' ? 'px-6 py-5 max-w-[70ch] mx-auto' : 'p-4'}>
          {loading ? (
            <div className="text-xs text-[var(--text-muted)] font-mono">…</div>
          ) : displayed.binary ? (
            <div className="text-xs text-[var(--text-muted)]">{t('liveViewBinaryHint')}</div>
          ) : !displayed.text ? (
            <div className="text-xs text-[var(--text-muted)]">{t('liveViewEmpty')}</div>
          ) : effectiveViewMode === 'preview' ? (
            <Suspense fallback={<div className="text-xs text-[var(--text-muted)] font-mono">…</div>}>
              <MarkdownView
                content={displayed.text}
                endpointId={tab.endpointId}
                filePath={currentPath}
                scrollContainerRef={contentScrollRef}
                onOpenRelativeDoc={handleOpenRelativeDoc}
                onCopyText={(txt) => performCopy(txt, t('liveViewCopied'))}
              />
            </Suspense>
          ) : (
            <pre
              className={`m-0 font-mono text-[12px] leading-relaxed text-[var(--text-primary)] select-text ${
                wordWrap ? 'whitespace-pre-wrap break-words' : 'whitespace-pre'
              }`}
            >
              {displayed.text}
            </pre>
          )}
        </div>
      </div>

      {/* Subtle Footer Status Bar */}
      <div className="h-6 px-3 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[10.5px] text-[var(--text-muted)] flex items-center justify-between gap-2 shrink-0 select-none">
        <div className="flex items-center gap-2 min-w-0 truncate">
          <Eye className="w-3 h-3 shrink-0" />
          <span>{readMode === 'document' ? t('liveViewModeDocument') : t('liveViewModeTail')}</span>
          {displayed.verifyMode && (
            <>
              <span className="opacity-50">·</span>
              <span className="font-mono">{displayed.verifyMode}</span>
            </>
          )}
        </div>
        <div className="font-mono tabular-nums shrink-0">
          {paused ? t('liveViewPaused') : `${intervalMs / 1000}s`}
        </div>
      </div>

      {/* Viewer Context Menu */}
      {ctxMenu && (
        <div
          style={{ left: Math.min(ctxMenu.x, window.innerWidth - 200), top: Math.min(ctxMenu.y, window.innerHeight - 160) }}
          onClick={(e) => e.stopPropagation()}
          className="fixed z-[60] w-48 p-1 rounded-lg bg-[var(--bg-popover)] border border-[var(--border-strong)] shadow-2xl text-xs text-[var(--text-primary)] select-none"
        >
          {ctxMenu.selectedText && (
            <button
              type="button"
              onClick={() => {
                setCtxMenu(null);
                void performCopy(ctxMenu.selectedText, t('liveViewCopied'));
              }}
              className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center justify-between"
            >
              <span>{t('liveViewCopySelection')}</span>
              <span className="font-mono text-[10px] text-[var(--text-muted)]">Ctrl+C</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => {
              setCtxMenu(null);
              void handleCopyPlainText();
            }}
            className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)]"
          >
            {t('liveViewCopyPlain')}
          </button>
          <button
            type="button"
            onClick={() => {
              setCtxMenu(null);
              void performCopy(displayed.text, t('liveViewCopied'));
            }}
            className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)]"
          >
            {effectiveViewMode === 'preview' ? t('liveViewCopyMarkdown') : t('liveViewCopyAll')}
          </button>
          <div className="my-1 border-t border-[var(--border-subtle)]" />
          <button
            type="button"
            onClick={() => {
              setCtxMenu(null);
              selectAllViewerContent();
            }}
            className="w-full px-2.5 py-1.5 rounded-md text-left hover:bg-[var(--bg-hover)] flex items-center justify-between"
          >
            <span>{t('ctxSelectAll')}</span>
            <span className="font-mono text-[10px] text-[var(--text-muted)]">Ctrl+A</span>
          </button>
        </div>
      )}

      {/* Edge & Corner Resize Handles */}
      {!maximized &&
        RESIZE_HANDLES.map(({ edge, className }) => (
          <div
            key={edge}
            onPointerDown={startResize(edge)}
            className={`absolute z-10 ${className}`}
          />
        ))}
      {!maximized && (
        <div
          aria-hidden="true"
          className="pointer-events-none absolute right-1 bottom-1 w-2.5 h-2.5 border-r-2 border-b-2 border-[var(--border-strong)] opacity-60"
        />
      )}
    </div>
  );
});
