import { useCallback, useEffect, useRef, useState, type RefObject, type UIEvent } from 'react';

/**
 * Viewport metrics + frame-coalesced scroll offset for the virtualized tables.
 */
export function useVirtualScroll(ref: RefObject<HTMLDivElement | null>, fallbackHeight: number) {
  const [scrollTop, setScrollTop] = useState(0);
  const [viewportHeight, setViewportHeight] = useState(fallbackHeight);
  const latestTop = useRef(0);
  const frame = useRef<number | null>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    setViewportHeight(el.clientHeight || fallbackHeight);
    const ro = new ResizeObserver(() => setViewportHeight(el.clientHeight || fallbackHeight));
    ro.observe(el);
    return () => ro.disconnect();
  }, [ref, fallbackHeight]);

  useEffect(
    () => () => {
      if (frame.current !== null) cancelAnimationFrame(frame.current);
    },
    [],
  );

  const onScroll = useCallback((e: UIEvent<HTMLDivElement>) => {
    latestTop.current = e.currentTarget.scrollTop;
    if (frame.current !== null) return;
    frame.current = requestAnimationFrame(() => {
      frame.current = null;
      setScrollTop(latestTop.current);
    });
  }, []);

  const resetScroll = useCallback(() => {
    if (ref.current) ref.current.scrollTop = 0;
    latestTop.current = 0;
    setScrollTop(0);
  }, [ref]);

  return { scrollTop, viewportHeight, onScroll, resetScroll };
}
