import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  ArrowDownToLine,
  Check,
  Copy,
  Eye,
  FileCode2,
  Maximize2,
  Minimize2,
  Pause,
  Play,
  RefreshCw,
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
import { useI18n } from '../i18n';

const INITIAL_WINDOW_BYTES = 128 * 1024;
const POLL_CHUNK_BYTES = 256 * 1024;
const MAX_BUFFER_CHARS = 512 * 1024;
const RECT_STORAGE_KEY = 'tuu-sftp-liveview-rect';

function loadInitialRect(): FloatingRect {
  const viewW = window.innerWidth;
  const viewH = window.innerHeight;
  try {
    const raw = localStorage.getItem(RECT_STORAGE_KEY);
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
  const preRef = useRef<HTMLPreElement>(null);
  const offsetRef = useRef<number>(-1);
  const inFlightRef = useRef<boolean>(false);
  const interactingRef = useRef<boolean>(false);
  const cleanupInteractionRef = useRef<(() => void) | null>(null);

  const rectRef = useRef<FloatingRect | null>(null);
  if (rectRef.current === null) {
    rectRef.current = loadInitialRect();
  }
  const [, setRect] = useState<FloatingRect>(rectRef.current);
  const [maximized, setMaximized] = useState(false);

  const [content, setContent] = useState('');
  const [fileSize, setFileSize] = useState(entry.size);
  const [truncated, setTruncated] = useState(false);
  const [binary, setBinary] = useState(false);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [paused, setPaused] = useState(false);
  const [autoScroll, setAutoScroll] = useState(true);
  const [intervalMs, setIntervalMs] = useState<number>(2000);
  const [copied, setCopied] = useState(false);

  const persistRect = useCallback((next: FloatingRect) => {
    try {
      localStorage.setItem(RECT_STORAGE_KEY, JSON.stringify(next));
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

  useEffect(() => {
    return () => {
      cleanupInteractionRef.current?.();
    };
  }, []);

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

  const pollOnce = useCallback(async (forceReset = false) => {
    if (inFlightRef.current || (!forceReset && interactingRef.current)) return;
    inFlightRef.current = true;
    try {
      const fromOffset = forceReset ? -1 : offsetRef.current;
      const limit = fromOffset < 0 ? INITIAL_WINDOW_BYTES : POLL_CHUNK_BYTES;
      const chunk = await api.readFileTail(tab.endpointId, entry.path, fromOffset, limit);
      offsetRef.current = chunk.offset;
      setFileSize(chunk.size);
      setError('');
      setBinary(chunk.binary);
      if (chunk.binary) {
        setContent('');
        return;
      }
      if (chunk.reset) {
        setTruncated(chunk.truncated);
        setContent(chunk.content);
      } else if (chunk.content.length > 0) {
        setContent((prev) => {
          const next = prev + chunk.content;
          if (next.length > MAX_BUFFER_CHARS) {
            setTruncated(true);
            const cut = next.indexOf('\n', next.length - MAX_BUFFER_CHARS);
            return cut >= 0 ? next.slice(cut + 1) : next.slice(next.length - MAX_BUFFER_CHARS);
          }
          return next;
        });
      }
    } catch (err) {
      setError(t('liveViewError', { err: String(err) }));
    } finally {
      inFlightRef.current = false;
      setLoading(false);
    }
  }, [entry.path, t, tab.endpointId]);

  useEffect(() => {
    offsetRef.current = -1;
    setLoading(true);
    void pollOnce(true);
  }, [pollOnce]);

  useEffect(() => {
    if (paused || binary) return;
    const timer = window.setInterval(() => {
      void pollOnce(false);
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [binary, intervalMs, paused, pollOnce]);

  useEffect(() => {
    if (!autoScroll || !preRef.current) return;
    preRef.current.scrollTop = preRef.current.scrollHeight;
  }, [autoScroll, content]);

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
    if (preRef.current) {
      preRef.current.style.pointerEvents = 'none';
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
      if (preRef.current) {
        preRef.current.style.pointerEvents = '';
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
    const el = preRef.current;
    if (!el) return;
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 36;
    if (!nearBottom && autoScroll) {
      setAutoScroll(false);
    } else if (nearBottom && !autoScroll) {
      setAutoScroll(true);
    }
  };

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(content);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      // Ignore clipboard permission failures.
    }
  };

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

  return (
    <div
      ref={containerRef}
      data-floating-window="live-view"
      tabIndex={-1}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.stopPropagation();
          onClose();
        }
      }}
      style={windowStyle}
      className="fixed z-50 flex flex-col bg-[var(--bg-surface)] border border-[var(--border-strong)] rounded-lg shadow-[0_12px_32px_rgba(0,0,0,0.28)] text-[var(--text-primary)] overflow-hidden focus:outline-none"
    >
      {/* Draggable Title Bar */}
      <div
        onPointerDown={startDrag}
        onDoubleClick={(e) => {
          if ((e.target as HTMLElement).closest('button, select, input, a')) return;
          setMaximized((m) => !m);
        }}
        className={`flex flex-wrap items-center gap-x-2 gap-y-1.5 px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] ${
          maximized ? 'cursor-default' : 'cursor-move'
        } select-none`}
      >
        <div className="flex items-center gap-2 min-w-0 flex-1">
          <Eye className="w-4 h-4 text-emerald-500 shrink-0" />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <span className="text-[12px] font-semibold truncate">{entry.name}</span>
              <span
                className={`px-1.5 py-0.5 rounded text-[10px] font-medium shrink-0 ${
                  paused
                    ? 'bg-[var(--bg-hover)] text-[var(--text-muted)]'
                    : 'bg-emerald-500/15 text-emerald-500'
                }`}
              >
                {paused ? t('liveViewPaused') : t('liveViewLive')}
              </span>
              <span className="text-[11px] font-mono text-[var(--text-muted)] shrink-0">
                {formatBytes(fileSize)}
              </span>
            </div>
            <div className="text-[10px] font-mono text-[var(--text-muted)] truncate">
              {tab.title}:{entry.path}
            </div>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-1 shrink-0">
          <select
            value={intervalMs}
            onChange={(e) => setIntervalMs(Number(e.target.value))}
            className="h-6 px-1.5 rounded bg-[var(--bg-input)] border border-[var(--border-strong)] text-[11px] text-[var(--text-primary)] focus:outline-none"
            aria-label={t('liveViewTitle')}
          >
            <option value={1000}>1s</option>
            <option value={2000}>2s</option>
            <option value={5000}>5s</option>
          </select>
          <button
            type="button"
            onClick={() => setPaused((p) => !p)}
            className="h-6 px-2 rounded border border-[var(--border-strong)] bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] text-[11px] flex items-center gap-1"
          >
            {paused ? <Play className="w-3 h-3" /> : <Pause className="w-3 h-3" />}
            <span>{paused ? t('liveViewLive') : t('liveViewPaused')}</span>
          </button>
          <button
            type="button"
            onClick={() => void pollOnce(false)}
            className="h-6 px-2 rounded border border-[var(--border-strong)] bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] text-[11px] flex items-center gap-1"
            title={t('liveViewRefreshNow')}
          >
            <RefreshCw className="w-3 h-3" />
            <span>{t('liveViewRefreshNow')}</span>
          </button>
          <button
            type="button"
            onClick={() => {
              setAutoScroll((prev) => {
                const next = !prev;
                if (next && preRef.current) {
                  preRef.current.scrollTop = preRef.current.scrollHeight;
                }
                return next;
              });
            }}
            className={`h-6 px-2 rounded border text-[11px] flex items-center gap-1 ${
              autoScroll
                ? 'border-blue-500/60 bg-blue-500/15 text-blue-500'
                : 'border-[var(--border-strong)] bg-[var(--bg-surface)] text-[var(--text-muted)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <ArrowDownToLine className="w-3 h-3" />
            <span>{t('liveViewFollow')}</span>
          </button>
          <button
            type="button"
            onClick={() => void handleCopy()}
            disabled={!content}
            className="h-6 px-2 rounded border border-[var(--border-strong)] bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] disabled:opacity-40 text-[11px] flex items-center gap-1"
          >
            {copied ? <Check className="w-3 h-3 text-emerald-500" /> : <Copy className="w-3 h-3" />}
            <span>{copied ? t('liveViewCopied') : t('liveViewCopyAll')}</span>
          </button>
          <button
            type="button"
            onClick={() => {
              onClose();
              onOpenInEditor(tab, entry);
            }}
            className="h-6 px-2 rounded border border-[var(--border-strong)] bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] text-[11px] flex items-center gap-1"
          >
            <FileCode2 className="w-3 h-3 text-purple-500" />
            <span>{t('liveViewOpenEditor')}</span>
          </button>
          <button
            type="button"
            onClick={() => setMaximized((m) => !m)}
            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)]"
            title={maximized ? t('liveViewRestore') : t('liveViewMaximize')}
            aria-label={maximized ? t('liveViewRestore') : t('liveViewMaximize')}
          >
            {maximized ? <Minimize2 className="w-3.5 h-3.5" /> : <Maximize2 className="w-3.5 h-3.5" />}
          </button>
          <button
            type="button"
            onClick={onClose}
            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)]"
            aria-label={t('syncClose')}
          >
            <X className="w-4 h-4" />
          </button>
        </div>
      </div>

      {(truncated || error) && (
        <div className="px-3.5 py-1.5 text-[11px] border-b border-[var(--border-subtle)] bg-[var(--bg-canvas)] flex items-center justify-between gap-2">
          {error ? (
            <span className="text-red-400 truncate">{error}</span>
          ) : (
            <span className="text-[var(--text-muted)]">{t('liveViewTruncatedHint')}</span>
          )}
        </div>
      )}

      <pre
        ref={preRef}
        onScroll={handleScroll}
        style={{ contain: 'layout style paint' }}
        className="flex-1 overflow-auto p-3.5 m-0 font-mono text-[12px] leading-relaxed bg-[var(--bg-canvas)] text-[var(--text-primary)] whitespace-pre select-text"
      >
        {loading
          ? '…'
          : binary
            ? t('liveViewBinaryHint')
            : content || t('liveViewEmpty')}
      </pre>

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
          className="pointer-events-none absolute right-1 bottom-1 w-2.5 h-2.5 border-r-2 border-b-2 border-[var(--border-strong)] opacity-70"
        />
      )}
    </div>
  );
});
