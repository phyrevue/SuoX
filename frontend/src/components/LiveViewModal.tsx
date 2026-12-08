import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  ArrowDownToLine,
  Check,
  Copy,
  Eye,
  FileCode2,
  Pause,
  Play,
  RefreshCw,
  X,
} from 'lucide-react';
import { api } from '../api/bridge';
import type { Entry, PaneTab } from '../types/models';
import { formatBytes } from '../utils/format';
import { useModalA11y } from '../utils/useModalA11y';
import { useI18n } from '../i18n';

const INITIAL_WINDOW_BYTES = 128 * 1024;
const POLL_CHUNK_BYTES = 256 * 1024;
const MAX_BUFFER_CHARS = 512 * 1024;

interface LiveViewModalProps {
  tab: PaneTab;
  entry: Entry;
  onClose: () => void;
  onOpenInEditor: () => void;
}

export const LiveViewModal: React.FC<LiveViewModalProps> = ({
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
  useModalA11y(containerRef, onClose);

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

  const pollOnce = useCallback(async (forceReset = false) => {
    if (inFlightRef.current) return;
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

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center p-4"
      style={{ backgroundColor: 'var(--bg-overlay)' }}
      onClick={onClose}
    >
      <div
        ref={containerRef}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-4xl h-[78vh] flex flex-col bg-[var(--bg-surface)] border border-[var(--border-strong)] rounded-lg shadow-2xl text-[var(--text-primary)] overflow-hidden"
      >
        <div className="flex items-center gap-2 px-3.5 py-2.5 border-b border-[var(--border-subtle)] bg-[var(--bg-panel)]">
          <Eye className="w-4 h-4 text-emerald-500 shrink-0" />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <span className="text-[12px] font-semibold truncate">{entry.name}</span>
              <span
                className={`px-1.5 py-0.5 rounded text-[10px] font-medium ${
                  paused
                    ? 'bg-[var(--bg-hover)] text-[var(--text-muted)]'
                    : 'bg-emerald-500/15 text-emerald-500'
                }`}
              >
                {paused ? t('liveViewPaused') : t('liveViewLive')}
              </span>
              <span className="text-[11px] font-mono text-[var(--text-muted)]">
                {formatBytes(fileSize)}
              </span>
            </div>
            <div className="text-[10px] font-mono text-[var(--text-muted)] truncate">
              {tab.title}:{entry.path}
            </div>
          </div>

          <div className="flex items-center gap-1 shrink-0">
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
                onOpenInEditor();
              }}
              className="h-6 px-2 rounded border border-[var(--border-strong)] bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] text-[11px] flex items-center gap-1"
            >
              <FileCode2 className="w-3 h-3 text-purple-500" />
              <span>{t('liveViewOpenEditor')}</span>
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
          className="flex-1 overflow-auto p-3.5 m-0 font-mono text-[12px] leading-relaxed bg-[var(--bg-canvas)] text-[var(--text-primary)] whitespace-pre select-text"
        >
          {loading
            ? '…'
            : binary
              ? t('liveViewBinaryHint')
              : content || t('liveViewEmpty')}
        </pre>
      </div>
    </div>
  );
};
