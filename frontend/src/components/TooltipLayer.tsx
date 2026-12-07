import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';

interface TooltipState {
  text: string;
  anchorRect: DOMRect;
  visible: boolean;
}

const SHOW_DELAY_MS = 380;
const WARM_DELAY_MS = 90;
const WARM_WINDOW_MS = 600;
const VIEWPORT_PAD = 8;
const OFFSET_Y = 7;

const SHORTCUT_SUFFIX_RE = /^(.*?)\s*\(((?:Ctrl|Alt|Shift|Cmd|Meta)\+[^()]+|F[1-9]|F1[0-2]|Backspace|Delete|Del|Esc|Enter|Tab|\/)\)$/;

function splitTooltipShortcut(raw: string): { label: string; shortcut?: string } {
  const m = raw.trim().match(SHORTCUT_SUFFIX_RE);
  if (!m) return { label: raw };
  return { label: m[1].trim(), shortcut: m[2] };
}

function findTooltipHost(start: EventTarget | null): { el: HTMLElement; text: string } | null {
  let node = start instanceof HTMLElement ? start : null;
  while (node) {
    const nativeTitle = node.getAttribute('title');
    if (nativeTitle) {
      node.setAttribute('data-tooltip', nativeTitle);
      node.removeAttribute('title');
      return { el: node, text: nativeTitle };
    }
    const cached = node.getAttribute('data-tooltip');
    if (cached) {
      return { el: node, text: cached };
    }
    node = node.parentElement;
  }
  return null;
}

export const TooltipLayer: React.FC = () => {
  const [tip, setTip] = useState<TooltipState | null>(null);
  const [pos, setPos] = useState<{ left: number; top: number; placement: 'bottom' | 'top' } | null>(null);
  const tipRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let activeEl: HTMLElement | null = null;
    let showTimer: number | null = null;
    let lastHiddenAt = 0;
    let pointerDown = false;

    const clearTimer = () => {
      if (showTimer !== null) {
        window.clearTimeout(showTimer);
        showTimer = null;
      }
    };

    const hide = () => {
      clearTimer();
      if (activeEl) {
        activeEl = null;
        lastHiddenAt = Date.now();
      }
      setTip(null);
      setPos(null);
    };

    const scheduleShow = (el: HTMLElement, text: string) => {
      clearTimer();
      const delay = Date.now() - lastHiddenAt < WARM_WINDOW_MS ? WARM_DELAY_MS : SHOW_DELAY_MS;
      showTimer = window.setTimeout(() => {
        showTimer = null;
        if (pointerDown || activeEl !== el || !document.contains(el)) return;
        const latest = el.getAttribute('title') || el.getAttribute('data-tooltip') || text;
        if (el.hasAttribute('title')) {
          el.setAttribute('data-tooltip', latest);
          el.removeAttribute('title');
        }
        if (!latest.trim()) return;
        const rect = el.getBoundingClientRect();
        if (rect.width === 0 && rect.height === 0) return;
        setTip({ text: latest, anchorRect: rect, visible: true });
      }, delay);
    };

    const onMouseOver = (e: MouseEvent) => {
      if (pointerDown) return;
      const hit = findTooltipHost(e.target);
      if (!hit) {
        if (activeEl) hide();
        return;
      }
      if (hit.el === activeEl) return;
      activeEl = hit.el;
      setTip(null);
      setPos(null);
      scheduleShow(hit.el, hit.text);
    };

    const onMouseOut = (e: MouseEvent) => {
      if (!activeEl) return;
      const related = e.relatedTarget as Node | null;
      if (related && activeEl.contains(related)) return;
      const hit = findTooltipHost(related);
      if (hit && hit.el === activeEl) return;
      hide();
    };

    const onMouseDown = () => {
      pointerDown = true;
      hide();
    };

    const onMouseUp = () => {
      pointerDown = false;
    };

    document.addEventListener('mouseover', onMouseOver, true);
    document.addEventListener('mouseout', onMouseOut, true);
    document.addEventListener('mousedown', onMouseDown, true);
    window.addEventListener('mouseup', onMouseUp, true);
    window.addEventListener('wheel', hide, true);
    window.addEventListener('keydown', hide, true);
    window.addEventListener('dragstart', hide, true);
    window.addEventListener('blur', hide);

    return () => {
      clearTimer();
      document.removeEventListener('mouseover', onMouseOver, true);
      document.removeEventListener('mouseout', onMouseOut, true);
      document.removeEventListener('mousedown', onMouseDown, true);
      window.removeEventListener('mouseup', onMouseUp, true);
      window.removeEventListener('wheel', hide, true);
      window.removeEventListener('keydown', hide, true);
      window.removeEventListener('dragstart', hide, true);
      window.removeEventListener('blur', hide);
    };
  }, []);

  useLayoutEffect(() => {
    if (!tip || !tipRef.current) return;
    const tipRect = tipRef.current.getBoundingClientRect();
    const { anchorRect } = tip;
    const vw = window.innerWidth;
    const vh = window.innerHeight;

    let left = anchorRect.left + anchorRect.width / 2 - tipRect.width / 2;
    left = Math.max(VIEWPORT_PAD, Math.min(vw - tipRect.width - VIEWPORT_PAD, left));

    let placement: 'bottom' | 'top' = 'bottom';
    let top = anchorRect.bottom + OFFSET_Y;
    if (top + tipRect.height + VIEWPORT_PAD > vh && anchorRect.top - OFFSET_Y - tipRect.height >= VIEWPORT_PAD) {
      placement = 'top';
      top = anchorRect.top - OFFSET_Y - tipRect.height;
    } else {
      top = Math.min(vh - tipRect.height - VIEWPORT_PAD, Math.max(VIEWPORT_PAD, top));
    }

    setPos({ left: Math.round(left), top: Math.round(top), placement });
  }, [tip]);

  if (!tip) return null;

  const { label, shortcut } = splitTooltipShortcut(tip.text);

  return (
    <div
      ref={tipRef}
      role="tooltip"
      style={
        pos
          ? {
              left: `${pos.left}px`,
              top: `${pos.top}px`,
              backgroundColor: 'var(--tooltip-bg)',
              borderColor: 'var(--tooltip-border)',
              boxShadow: 'var(--tooltip-shadow)',
            }
          : { left: '-9999px', top: '-9999px', opacity: 0 }
      }
      className={`fixed z-[100] pointer-events-none max-w-[320px] px-2.5 py-1.5 rounded-md text-[var(--text-primary)] border text-[11px] leading-snug ${
        pos ? (pos.placement === 'top' ? 'tooltip-enter-top' : 'tooltip-enter-bottom') : ''
      }`}
    >
      <div className="flex items-center gap-1.5 break-words">
        <span>{label}</span>
        {shortcut && (
          <kbd className="shrink-0 px-1.5 py-0.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[10px] leading-none font-mono text-[var(--text-muted)]">
            {shortcut}
          </kbd>
        )}
      </div>
    </div>
  );
};
