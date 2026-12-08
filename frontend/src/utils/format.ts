import type { Entry, ItemState, PaneTab, RouteMode } from '../types/models';
import type { I18nKey } from '../i18n';

// localeCompare allocates a collator per call; one shared instance keeps large
// directory sorts cheap, and numeric ordering puts file2 before file10.
const nameCollator = new Intl.Collator(undefined, { numeric: true });

export function getVisibleSortedEntries(tab: PaneTab | undefined): Entry[] {
  if (!tab) return [];
  const q = tab.filter.trim().toLowerCase();
  const filtered = tab.entries.filter((e) => {
    if (!tab.showHidden && e.name.startsWith('.')) return false;
    if (q && !e.name.toLowerCase().includes(q)) return false;
    return true;
  });
  const dirFactor = tab.sortAsc ? 1 : -1;
  return filtered.sort((a, b) => {
    if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
    switch (tab.sortBy) {
      case 'size':
        if (a.size !== b.size) return (a.size - b.size) * dirFactor;
        return nameCollator.compare(a.name, b.name) * dirFactor;
      case 'mtime':
        if (a.modTimeUnix !== b.modTimeUnix) return (a.modTimeUnix - b.modTimeUnix) * dirFactor;
        return nameCollator.compare(a.name, b.name) * dirFactor;
      default:
        return nameCollator.compare(a.name, b.name) * dirFactor;
    }
  });
}

export function formatBytes(bytes: number): string {
  if (bytes < 0) return '-';
  if (bytes === 0) return '0 B';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  const val = bytes / Math.pow(1024, i);
  return `${val >= 10 || i === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[i]}`;
}

export function formatSpeed(bps: number): string {
  if (!bps || bps <= 0) return '';
  return `${formatBytes(bps)}/s`;
}

export function formatMode(mode: number, isDir: boolean, isSymlink: boolean): string {
  const prefix = isSymlink ? 'l' : isDir ? 'd' : '-';
  const perms = mode & 0o777;
  const chars = [
    perms & 0o400 ? 'r' : '-',
    perms & 0o200 ? 'w' : '-',
    perms & 0o100 ? 'x' : '-',
    perms & 0o040 ? 'r' : '-',
    perms & 0o020 ? 'w' : '-',
    perms & 0o010 ? 'x' : '-',
    perms & 0o004 ? 'r' : '-',
    perms & 0o002 ? 'w' : '-',
    perms & 0o001 ? 'x' : '-',
  ];
  return prefix + chars.join('');
}

export function formatTime(unixSec: number): string {
  if (!unixSec) return '-';
  const d = new Date(unixSec * 1000);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function parentDir(p: string): string {
  if (!p || p === '/') return '/';
  const cleaned = p.replace(/\/+$/, '');
  const idx = cleaned.lastIndexOf('/');
  if (idx <= 0) return '/';
  return cleaned.slice(0, idx);
}

export function joinPath(dir: string, name: string): string {
  if (!dir || dir === '/') return '/' + name.replace(/^\/+/, '');
  return dir.replace(/\/+$/, '') + '/' + name.replace(/^\/+/, '');
}

export function isSingleName(name: string): boolean {
  return name !== '' && name !== '.' && name !== '..' && !/[/\\\0]/.test(name);
}

export function hasFileExtension(name: string): boolean {
  const trimmed = name.startsWith('.') ? name.slice(1) : name;
  const dot = trimmed.lastIndexOf('.');
  return dot > 0 && dot < trimmed.length - 1;
}

export function routeBadge(mode: RouteMode): { key: I18nKey; className: string } {
  switch (mode) {
    case 's2s_push':
      return { key: 'routeS2SPush', className: 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-300 border-emerald-500/40' };
    case 's2s_pull':
      return { key: 'routeS2SPull', className: 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-300 border-emerald-500/40' };
    case 'same_host':
      return { key: 'routeSameHost', className: 'bg-cyan-500/15 text-cyan-600 dark:text-cyan-300 border-cyan-500/40' };
    case 'same_host_copy':
      return { key: 'routeSameHostCopy', className: 'bg-cyan-500/15 text-cyan-600 dark:text-cyan-300 border-cyan-500/40' };
    case 'relay':
      return { key: 'routeRelay', className: 'bg-amber-500/15 text-amber-600 dark:text-amber-300 border-amber-500/40' };
    case 'sftp':
      return { key: 'routeSFTP', className: 'bg-blue-500/15 text-blue-600 dark:text-blue-300 border-blue-500/40' };
    default:
      return { key: 'routeLocal', className: 'bg-slate-500/15 text-slate-600 dark:text-slate-300 border-slate-500/40' };
  }
}

export function stateBadge(state: ItemState): { key: I18nKey; className: string } {
  switch (state) {
    case 'done':
      return { key: 'stateDone', className: 'text-emerald-600 dark:text-emerald-400' };
    case 'transferring':
      return { key: 'stateTransferring', className: 'text-blue-600 dark:text-blue-400' };
    case 'verifying':
      return { key: 'stateVerifying', className: 'text-purple-600 dark:text-purple-400' };
    case 'committing':
    case 'target_committed':
    case 'quarantining_source':
    case 'deleting_source':
      return { key: 'stateCommitting', className: 'text-cyan-600 dark:text-cyan-400' };
    case 'paused':
      return { key: 'statePaused', className: 'text-amber-600 dark:text-amber-400' };
    case 'completed_source_changed':
      return { key: 'stateSourceChanged', className: 'text-amber-600 dark:text-amber-300' };
    case 'completed_source_retained':
      return { key: 'stateSourceRetained', className: 'text-amber-600 dark:text-amber-300' };
    case 'failed':
      return { key: 'stateFailed', className: 'text-rose-600 dark:text-rose-400' };
    case 'canceled':
      return { key: 'stateCanceled', className: 'text-[var(--text-muted)]' };
    default:
      return { key: 'statePending', className: 'text-[var(--text-muted)]' };
  }
}
