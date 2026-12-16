export const ARCHIVE_FORMATS = ['tar.gz', 'zip', 'tar.xz', 'tar.zst', 'tar'] as const;

export type ArchiveFormat = (typeof ARCHIVE_FORMATS)[number];

export interface ParsedArchive {
  format: string;
  ext: string;
  stem: string;
}

const EXTRACT_EXT_SPECS: ReadonlyArray<{ ext: string; format: string }> = [
  { ext: '.tar.gz', format: 'tar.gz' },
  { ext: '.tar.bz2', format: 'tar.bz2' },
  { ext: '.tar.xz', format: 'tar.xz' },
  { ext: '.tar.zst', format: 'tar.zst' },
  { ext: '.tbz2', format: 'tar.bz2' },
  { ext: '.tzst', format: 'tar.zst' },
  { ext: '.tgz', format: 'tar.gz' },
  { ext: '.tbz', format: 'tar.bz2' },
  { ext: '.txz', format: 'tar.xz' },
  { ext: '.tar', format: 'tar' },
  { ext: '.zip', format: 'zip' },
  { ext: '.bz2', format: 'bz2' },
  { ext: '.zst', format: 'zst' },
  { ext: '.rar', format: 'rar' },
  { ext: '.gz', format: 'gz' },
  { ext: '.xz', format: 'xz' },
  { ext: '.7z', format: '7z' },
];

const COMPRESS_STRIP_EXTS = [
  '.tar.gz',
  '.tar.xz',
  '.tar.zst',
  '.tar',
  '.zip',
  '.tgz',
  '.txz',
  '.tzst',
] as const;

export function parseArchiveName(filename: string): ParsedArchive | null {
  const lower = filename.toLowerCase();
  for (const spec of EXTRACT_EXT_SPECS) {
    if (lower.endsWith(spec.ext)) {
      const stem = filename.slice(0, filename.length - spec.ext.length);
      if (!stem || stem === '.' || stem === '..') {
        return null;
      }
      return { format: spec.format, ext: spec.ext, stem };
    }
  }
  return null;
}

export function defaultArchiveBaseName(
  entries: ReadonlyArray<{ name: string; isDir?: boolean }>,
  fallbackDirName?: string,
): string {
  if (entries.length === 1) {
    const entry = entries[0];
    if (entry.isDir) {
      return entry.name || 'archive';
    }
    const parsed = parseArchiveName(entry.name);
    if (parsed) {
      return parsed.stem;
    }
    const dot = entry.name.lastIndexOf('.');
    if (dot > 0) {
      return entry.name.slice(0, dot);
    }
    return entry.name || 'archive';
  }
  const cleanFallback = fallbackDirName?.trim();
  if (cleanFallback && cleanFallback !== '/' && cleanFallback !== '.' && cleanFallback !== '..') {
    return cleanFallback;
  }
  return 'archive';
}

export function applyArchiveExtension(name: string, format: ArchiveFormat): string {
  const trimmed = name.trim();
  if (!trimmed) {
    return '';
  }
  const lower = trimmed.toLowerCase();
  let stem = trimmed;
  for (const ext of COMPRESS_STRIP_EXTS) {
    if (lower.endsWith(ext) && trimmed.length > ext.length) {
      stem = trimmed.slice(0, trimmed.length - ext.length);
      break;
    }
  }
  return `${stem}.${format}`;
}
