import type { DiffEntry, SyncDirection } from '../types/models';

export function selectableSyncEntries(entries: DiffEntry[], direction: SyncDirection): DiffEntry[] {
  return entries.filter((entry) => {
    if (entry.isDir || entry.typeConflict) return false;
    const fromLeft = entry.status === 'left_only' || entry.status === 'left_newer';
    const fromRight = entry.status === 'right_only' || entry.status === 'right_newer';
    if (direction === 'left_to_right') return fromLeft || entry.status === 'different';
    if (direction === 'right_to_left') return fromRight || entry.status === 'different';
    return fromLeft || fromRight;
  });
}

export function selectedSyncEntries(entries: DiffEntry[], direction: SyncDirection, selection: ReadonlySet<string>): DiffEntry[] {
  return selectableSyncEntries(entries, direction).filter((entry) => selection.has(entry.relPath));
}
