import type { OptionalColumnKey, TableColumnConfig } from '../types/models';

export const OPTIONAL_COLUMN_ORDER: readonly OptionalColumnKey[] = ['size', 'perms', 'mtime'] as const;

export const NAME_COLUMN_MIN_WIDTH = 120;

export const COLUMN_LIMITS: Record<OptionalColumnKey, { min: number; max: number; defaultWidth: number }> = {
  size: { min: 58, max: 220, defaultWidth: 84 },
  perms: { min: 70, max: 180, defaultWidth: 96 },
  mtime: { min: 96, max: 240, defaultWidth: 132 },
};

export const DEFAULT_COLUMN_CONFIG: TableColumnConfig = {
  visible: { size: true, perms: true, mtime: true },
  widths: {
    size: COLUMN_LIMITS.size.defaultWidth,
    perms: COLUMN_LIMITS.perms.defaultWidth,
    mtime: COLUMN_LIMITS.mtime.defaultWidth,
  },
};

const STORAGE_KEY = 'tuu-sftp-columns-v1';

export function clampColumnWidth(col: OptionalColumnKey, value: number): number {
  const { min, max } = COLUMN_LIMITS[col];
  if (!Number.isFinite(value)) return COLUMN_LIMITS[col].defaultWidth;
  return Math.round(Math.max(min, Math.min(max, value)));
}

export function loadColumnConfig(): TableColumnConfig {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return DEFAULT_COLUMN_CONFIG;
    const parsed = JSON.parse(raw) as Partial<TableColumnConfig>;
    return {
      visible: {
        size: parsed.visible?.size ?? DEFAULT_COLUMN_CONFIG.visible.size,
        perms: parsed.visible?.perms ?? DEFAULT_COLUMN_CONFIG.visible.perms,
        mtime: parsed.visible?.mtime ?? DEFAULT_COLUMN_CONFIG.visible.mtime,
      },
      widths: {
        size: clampColumnWidth('size', parsed.widths?.size ?? DEFAULT_COLUMN_CONFIG.widths.size),
        perms: clampColumnWidth('perms', parsed.widths?.perms ?? DEFAULT_COLUMN_CONFIG.widths.perms),
        mtime: clampColumnWidth('mtime', parsed.widths?.mtime ?? DEFAULT_COLUMN_CONFIG.widths.mtime),
      },
    };
  } catch {
    return DEFAULT_COLUMN_CONFIG;
  }
}

export function saveColumnConfig(config: TableColumnConfig): void {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(config));
  } catch {
    // Ignore storage quota / privacy errors.
  }
}

/**
 * Computes next column widths when dragging the divider on the left edge of `rightCol`.
 * If `leftCol` is null, the divider is between the flexible `name` column and `rightCol`.
 */
export function resizeColumnPair(
  startWidths: Record<OptionalColumnKey, number>,
  leftCol: OptionalColumnKey | null,
  rightCol: OptionalColumnKey,
  dx: number,
  startNameWidth: number,
): Record<OptionalColumnKey, number> {
  if (leftCol === null) {
    const startRight = startWidths[rightCol];
    const maxNameShrink = Math.max(0, startNameWidth - NAME_COLUMN_MIN_WIDTH);
    const maxRight = Math.min(COLUMN_LIMITS[rightCol].max, startRight + maxNameShrink);
    const nextRight = Math.round(Math.max(COLUMN_LIMITS[rightCol].min, Math.min(maxRight, startRight - dx)));
    return { ...startWidths, [rightCol]: nextRight };
  }

  const startLeft = startWidths[leftCol];
  const startRight = startWidths[rightCol];
  const minDx = Math.max(
    COLUMN_LIMITS[leftCol].min - startLeft,
    startRight - COLUMN_LIMITS[rightCol].max,
  );
  const maxDx = Math.min(
    COLUMN_LIMITS[leftCol].max - startLeft,
    startRight - COLUMN_LIMITS[rightCol].min,
  );
  const applied = Math.round(Math.max(minDx, Math.min(maxDx, dx)));
  return {
    ...startWidths,
    [leftCol]: startLeft + applied,
    [rightCol]: startRight - applied,
  };
}
