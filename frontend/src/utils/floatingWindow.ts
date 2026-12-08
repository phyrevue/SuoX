export interface FloatingRect {
  x: number;
  y: number;
  w: number;
  h: number;
}

export type ResizeEdge = 'n' | 's' | 'e' | 'w' | 'ne' | 'nw' | 'se' | 'sw';

export const LIVE_VIEW_MIN_WIDTH = 420;
export const LIVE_VIEW_MIN_HEIGHT = 240;

export function defaultFloatingRect(viewW: number, viewH: number): FloatingRect {
  const maxW = Math.max(LIVE_VIEW_MIN_WIDTH, viewW - 48);
  const maxH = Math.max(LIVE_VIEW_MIN_HEIGHT, viewH - 80);
  const w = Math.min(840, maxW);
  const h = Math.min(560, maxH);
  return clampFloatingRect(
    {
      x: Math.round((viewW - w) / 2),
      y: Math.round((viewH - h) / 2),
      w,
      h,
    },
    viewW,
    viewH,
  );
}

export function clampFloatingRect(rect: FloatingRect, viewW: number, viewH: number): FloatingRect {
  const maxW = Math.max(240, viewW - 16);
  const maxH = Math.max(180, viewH - 16);
  const minW = Math.min(LIVE_VIEW_MIN_WIDTH, maxW);
  const minH = Math.min(LIVE_VIEW_MIN_HEIGHT, maxH);

  const w = Math.round(Math.min(maxW, Math.max(minW, rect.w)));
  const h = Math.round(Math.min(maxH, Math.max(minH, rect.h)));
  // Keep at least 120px horizontally and 40px of the header bar reachable inside viewport.
  const minX = Math.min(8, 120 - w);
  const maxX = Math.max(minX, viewW - 120);
  const maxY = Math.max(0, viewH - 44);

  const x = Math.round(Math.min(maxX, Math.max(minX, rect.x)));
  const y = Math.round(Math.min(maxY, Math.max(0, rect.y)));
  return { x, y, w, h };
}

export function moveFloatingRect(
  start: FloatingRect,
  dx: number,
  dy: number,
  viewW: number,
  viewH: number,
): FloatingRect {
  return clampFloatingRect(
    {
      x: start.x + dx,
      y: start.y + dy,
      w: start.w,
      h: start.h,
    },
    viewW,
    viewH,
  );
}

export function resizeFloatingRect(
  start: FloatingRect,
  edge: ResizeEdge,
  dx: number,
  dy: number,
  viewW: number,
  viewH: number,
): FloatingRect {
  const maxW = Math.max(240, viewW - 16);
  const maxH = Math.max(180, viewH - 16);
  const minW = Math.min(LIVE_VIEW_MIN_WIDTH, maxW);
  const minH = Math.min(LIVE_VIEW_MIN_HEIGHT, maxH);

  let { x, y, w, h } = start;

  if (edge.includes('e')) {
    w = Math.min(maxW, Math.max(minW, start.w + dx));
  }
  if (edge.includes('s')) {
    h = Math.min(maxH, Math.max(minH, start.h + dy));
  }
  if (edge.includes('w')) {
    const right = start.x + start.w;
    const nextW = Math.min(maxW, Math.max(minW, start.w - dx));
    w = nextW;
    x = right - nextW;
  }
  if (edge.includes('n')) {
    const bottom = start.y + start.h;
    const clampedTop = Math.max(0, Math.min(bottom - minH, start.y + dy));
    y = clampedTop;
    h = Math.min(maxH, bottom - clampedTop);
  }

  return clampFloatingRect({ x, y, w, h }, viewW, viewH);
}
