export type PaneSide = 'left' | 'right';

export interface DualPaneTabState<T extends { id: string }> {
  leftTabs: T[];
  rightTabs: T[];
  leftActiveId: string;
  rightActiveId: string;
}

export interface MoveTabResult<T extends { id: string }> extends DualPaneTabState<T> {
  changed: boolean;
  spawnedFallback?: { side: PaneSide; tab: T };
}

/**
 * Reorders a tab within the same pane or moves it across the left/right panes.
 * `targetIndex` is the insertion slot in the destination tab list BEFORE removal
 * (`0` = before first tab, `dst.length` = append after last tab).
 * If moving the sole tab out of a pane, `createFallbackTab` populates the emptied
 * source pane so neither pane ever becomes tab-less.
 */
export function moveTabBetweenPanes<T extends { id: string }>(
  state: DualPaneTabState<T>,
  fromSide: PaneSide,
  tabId: string,
  toSide: PaneSide,
  targetIndex: number,
  createFallbackTab: () => T,
): MoveTabResult<T> {
  if (fromSide === toSide) {
    const list = fromSide === 'left' ? state.leftTabs : state.rightTabs;
    const fromIdx = list.findIndex((t) => t.id === tabId);
    if (fromIdx < 0) {
      return { ...state, changed: false };
    }
    const clampedTarget = Math.max(0, Math.min(list.length, targetIndex));
    const insertIdx = fromIdx < clampedTarget ? clampedTarget - 1 : clampedTarget;
    if (insertIdx === fromIdx) {
      return { ...state, changed: false };
    }
    const next = list.slice();
    const [moved] = next.splice(fromIdx, 1);
    next.splice(insertIdx, 0, moved);
    return fromSide === 'left'
      ? { ...state, leftTabs: next, leftActiveId: moved.id, changed: true }
      : { ...state, rightTabs: next, rightActiveId: moved.id, changed: true };
  }

  const srcList = fromSide === 'left' ? state.leftTabs : state.rightTabs;
  const dstList = toSide === 'left' ? state.leftTabs : state.rightTabs;
  const srcActive = fromSide === 'left' ? state.leftActiveId : state.rightActiveId;

  const fromIdx = srcList.findIndex((t) => t.id === tabId);
  if (fromIdx < 0) {
    return { ...state, changed: false };
  }

  const nextSrc = srcList.slice();
  const [moved] = nextSrc.splice(fromIdx, 1);
  let nextSrcActive = srcActive;
  let spawnedFallback: { side: PaneSide; tab: T } | undefined;

  if (nextSrc.length === 0) {
    const fallback = createFallbackTab();
    nextSrc.push(fallback);
    nextSrcActive = fallback.id;
    spawnedFallback = { side: fromSide, tab: fallback };
  } else if (srcActive === tabId) {
    nextSrcActive = nextSrc[Math.min(fromIdx, nextSrc.length - 1)].id;
  }

  const nextDst = dstList.slice();
  const clampedTarget = Math.max(0, Math.min(nextDst.length, targetIndex));
  nextDst.splice(clampedTarget, 0, moved);

  if (fromSide === 'left') {
    return {
      leftTabs: nextSrc,
      leftActiveId: nextSrcActive,
      rightTabs: nextDst,
      rightActiveId: moved.id,
      changed: true,
      spawnedFallback,
    };
  }
  return {
    leftTabs: nextDst,
    leftActiveId: moved.id,
    rightTabs: nextSrc,
    rightActiveId: nextSrcActive,
    changed: true,
    spawnedFallback,
  };
}
