import React, { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react';

/**
 * Motion primitives shared by every animated surface.
 *
 * Durations mirror the `--motion-*` custom properties in index.css; keep the
 * two in sync. Only opacity and transform are animated so WebKitGTK can run
 * them on the compositor — SuoX disables WebKit's damage-driven partial
 * repaints on Linux (see window_linux_webkit41.go), so every animated frame is
 * a full repaint and long or layout-bound animations are noticeably expensive.
 */
export type PresenceVariant = 'dialog' | 'menu' | 'toast' | 'window';

export const MOTION_EXIT_MS: Record<PresenceVariant, number> = {
  dialog: 120,
  menu: 90,
  toast: 160,
  window: 120,
};

/** Duration of expand/collapse transitions such as the transfer drawer. */
export const MOTION_BASE_MS = 180;

/** Matches `--ease-out` in index.css, for Web Animations driven from JS. */
export const MOTION_EASE_OUT = 'cubic-bezier(0.16, 1, 0.3, 1)';

/** True when the OS asks for reduced motion or the app forces it via `html[data-motion="reduce"]`. */
export function isReducedMotion(): boolean {
  if (typeof window === 'undefined') return false;
  if (document.documentElement.dataset.motion === 'reduce') return true;
  return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false;
}

function effectiveMs(ms: number): number {
  return isReducedMotion() ? 0 : ms;
}

/**
 * Keeps something mounted for `exitMs` after `open` turns false so it can play
 * an exit animation. `mounted` is already true in the render where `open`
 * becomes true, and stays true in the render where it becomes false.
 */
export function usePresenceState(
  open: boolean,
  exitMs: number,
): { mounted: boolean; exiting: boolean; exitPending: boolean } {
  const [exiting, setExiting] = useState(false);
  const prevOpen = useRef(open);

  useLayoutEffect(() => {
    const was = prevOpen.current;
    prevOpen.current = open;
    if (was === open) return;
    // Always go through the exiting state (even with a 0 ms duration) so the
    // closing render is followed by one that unmounts.
    setExiting(!open);
  }, [open]);

  useEffect(() => {
    if (!exiting) return;
    const id = window.setTimeout(() => setExiting(false), effectiveMs(exitMs));
    return () => window.clearTimeout(id);
  }, [exiting, exitMs]);

  // prevOpen still holds the previous value during the render in which `open`
  // flips to false, which keeps the element mounted until `exiting` is set.
  const mounted = open || exiting || prevOpen.current;
  // `exiting` is the visual state; `exitPending` means an exit timer is still
  // running, which is also true for one render after reopening mid-exit.
  return { mounted, exiting: mounted && !open, exitPending: exiting };
}

function isPresent(children: ReactNode): boolean {
  return children !== null && children !== undefined && children !== false && children !== '';
}

/**
 * Wraps a conditional render (`<Presence>{cond && <Dialog/>}</Presence>`) and
 * replays the last rendered element with an exit animation after `cond` turns
 * falsy. The exiting copy is the same component instance (so it keeps its
 * state while fading out) and is `inert`, so it cannot be clicked, focused or
 * submitted a second time. Reopening during an exit mounts a fresh instance.
 *
 * Variants (styled in index.css):
 *  - dialog: child is a full-screen overlay whose first child is the panel
 *  - menu / toast / window: child is the floating element itself
 */
export function Presence({ children, variant = 'dialog' }: { children: ReactNode; variant?: PresenceVariant }) {
  const present = isPresent(children);
  const cache = useRef<ReactNode>(null);
  if (present) cache.current = children;

  const { mounted, exitPending } = usePresenceState(present, MOTION_EXIT_MS[variant]);
  const [generation, setGeneration] = useState(0);
  const reopenedWhileExiting = present && exitPending;

  useLayoutEffect(() => {
    if (reopenedWhileExiting) setGeneration((g) => g + 1);
  }, [reopenedWhileExiting]);

  useEffect(() => {
    if (!mounted) cache.current = null;
  }, [mounted]);

  if (!mounted) return null;
  return (
    <PresenceFrame key={generation + (reopenedWhileExiting ? 1 : 0)} variant={variant} exiting={!present}>
      {present ? children : cache.current}
    </PresenceFrame>
  );
}

/** Layout-neutral wrapper that carries the presence state for the CSS animations. */
export function PresenceFrame({
  children,
  variant,
  exiting,
}: {
  children: ReactNode;
  variant: PresenceVariant;
  exiting: boolean;
}) {
  return (
    <div style={{ display: 'contents' }} data-presence={exiting ? 'exit' : 'enter'} data-pv={variant} inert={exiting}>
      {children}
    </div>
  );
}

function sameOrder(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((key, i) => key === b[i]);
}

/**
 * FLIP animation for a reorderable row of items (pane tabs). Direct children
 * marked with `data-flip-key` slide from their old position when the order of
 * `flipKeys` changes, and newly added keys fade in.
 *
 * A class component because `getSnapshotBeforeUpdate` is the only hook that
 * runs after render but before React mutates the DOM, which is where the old
 * positions have to be read. Positions are measured only when the order
 * changes, so ordinary re-renders cost nothing.
 */
export class FlipGroup extends React.Component<
  { flipKeys: readonly string[]; children: ReactNode },
  object,
  Map<string, DOMRect> | null
> {
  private readonly ref = React.createRef<HTMLDivElement>();

  private items(): HTMLElement[] {
    const root = this.ref.current;
    return root ? Array.from(root.querySelectorAll<HTMLElement>(':scope > [data-flip-key]')) : [];
  }

  getSnapshotBeforeUpdate(prev: Readonly<{ flipKeys: readonly string[] }>): Map<string, DOMRect> | null {
    if (sameOrder(prev.flipKeys, this.props.flipKeys) || isReducedMotion()) return null;
    const rects = new Map<string, DOMRect>();
    for (const el of this.items()) rects.set(el.dataset.flipKey!, el.getBoundingClientRect());
    return rects;
  }

  componentDidUpdate(_prev: unknown, _state: unknown, before: Map<string, DOMRect> | null) {
    if (!before || typeof Element.prototype.animate !== 'function') return;
    for (const el of this.items()) {
      const old = before.get(el.dataset.flipKey!);
      if (!old) {
        el.animate(
          [
            { opacity: 0, transform: 'translateY(4px)' },
            { opacity: 1, transform: 'none' },
          ],
          { duration: MOTION_BASE_MS, easing: MOTION_EASE_OUT },
        );
        continue;
      }
      const now = el.getBoundingClientRect();
      const dx = old.left - now.left;
      const dy = old.top - now.top;
      if (Math.abs(dx) < 0.5 && Math.abs(dy) < 0.5) continue;
      el.animate([{ transform: `translate(${dx}px, ${dy}px)` }, { transform: 'none' }], {
        duration: MOTION_BASE_MS,
        easing: MOTION_EASE_OUT,
      });
    }
  }

  render() {
    return (
      <div ref={this.ref} style={{ display: 'contents' }}>
        {this.props.children}
      </div>
    );
  }
}
