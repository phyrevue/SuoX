export const MARKDOWN_RENDER_MAX_BYTES = 2 * 1024 * 1024;
export const DOCUMENT_SNAPSHOT_MAX_BYTES = 4 * 1024 * 1024;

const MARKDOWN_EXT_RE = /\.(md|markdown|mdx|mdown|mkd)$/i;

export function isMarkdownFileName(name: string): boolean {
  return MARKDOWN_EXT_RE.test(name.trim());
}

/**
 * Strict URL allowlist for rendered Markdown links & images.
 * Rejects javascript:, vbscript:, data:, blob:, file:, and control-character bypasses.
 */
export function sanitizeMarkdownUrl(rawUrl: string): string {
  if (typeof rawUrl !== 'string') return '';
  const trimmed = rawUrl.trim();
  if (!trimmed) return '';
  // Reject ASCII control characters & whitespace obfuscation inside scheme.
  if (/[\u0000-\u001f\u007f]/.test(trimmed)) return '';

  let decoded = trimmed;
  try {
    decoded = decodeURIComponent(trimmed);
  } catch {
    // Keep original trimmed string if percent-encoding is malformed.
  }
  const normalized = decoded.replace(/[\s\u0000-\u001f\u007f]+/g, '');
  if (!normalized) return '';

  if (trimmed.startsWith('#')) {
    return trimmed;
  }
  if (trimmed.startsWith('//')) {
    // Disallow protocol-relative URLs that could leak requests.
    return '';
  }

  const schemeMatch = normalized.match(/^([a-zA-Z][a-zA-Z0-9+.-]*):/);
  if (schemeMatch) {
    const scheme = schemeMatch[1].toLowerCase();
    if (scheme === 'http' || scheme === 'https' || scheme === 'mailto') {
      return trimmed;
    }
    return '';
  }

  // Relative path (e.g. ./other.md, plots/fig.png, ../README.md).
  return trimmed;
}

export function isExternalHttpUrl(url: string): boolean {
  return /^https?:\/\//i.test(url.trim());
}

/**
 * Verifies a relative Markdown asset path does not traverse above the document's
 * own directory (defense-in-depth matching backend `ReadFileAsset` containment).
 */
export function isContainedRelativeAssetPath(rawHref: string): boolean {
  const safe = sanitizeMarkdownUrl(rawHref);
  if (!safe || safe.startsWith('#') || isExternalHttpUrl(safe) || /^mailto:/i.test(safe)) {
    return false;
  }
  const stripped = safe.split(/[?#]/)[0].trim();
  if (!stripped) return false;
  let decoded = stripped;
  try {
    decoded = decodeURIComponent(stripped);
  } catch {
    return false;
  }
  if (/[\u0000-\u001f\u007f]/.test(decoded)) return false;
  const normalized = decoded.replace(/\\/g, '/');
  if (normalized.startsWith('/') || /^[a-zA-Z]:/.test(normalized)) {
    return false;
  }
  let depth = 0;
  for (const seg of normalized.split('/')) {
    if (!seg || seg === '.') continue;
    if (seg === '..') {
      depth -= 1;
      if (depth < 0) return false;
    } else {
      depth += 1;
    }
  }
  return depth > 0;
}

export function isRelativeAssetUrl(url: string): boolean {
  return isContainedRelativeAssetPath(url);
}

/**
 * Resolves a relative Markdown link (like ./notes.md or ../README.md) against
 * the currently viewed document's POSIX path.
 */
export function resolveRelativeDocumentPath(baseFilePath: string, relHref: string): string | null {
  const safe = sanitizeMarkdownUrl(relHref);
  if (!safe || safe.startsWith('#') || isExternalHttpUrl(safe) || /^mailto:/i.test(safe)) {
    return null;
  }
  const cleanedHref = safe.split(/[?#]/)[0];
  if (!cleanedHref || cleanedHref.startsWith('/')) return null;

  const lastSlash = baseFilePath.lastIndexOf('/');
  const baseDir = lastSlash > 0 ? baseFilePath.slice(0, lastSlash) : '/';
  const parts = (baseDir === '/' ? [] : baseDir.split('/').filter(Boolean));
  for (const seg of cleanedHref.replace(/\\/g, '/').split('/')) {
    if (!seg || seg === '.') continue;
    if (seg === '..') {
      if (parts.length > 0) parts.pop();
    } else {
      parts.push(seg);
    }
  }
  return '/' + parts.join('/');
}

export interface ParsedFrontmatter {
  entries: Array<{ key: string; value: string }>;
  body: string;
}

/**
 * Extracts leading YAML frontmatter (`---\n...\n---`) so LiveView can render a
 * clean metadata header instead of raw dashes or broken horizontal rules.
 */
export function extractFrontmatter(markdown: string): ParsedFrontmatter {
  const normalized = markdown.replace(/\r\n/g, '\n');
  if (!normalized.startsWith('---\n')) {
    return { entries: [], body: markdown };
  }
  const endIdx = normalized.indexOf('\n---\n', 4);
  const altEndIdx = endIdx === -1 && normalized.endsWith('\n---') ? normalized.length - 4 : endIdx;
  if (altEndIdx === -1) {
    return { entries: [], body: markdown };
  }
  const block = normalized.slice(4, altEndIdx);
  const body = normalized.slice(altEndIdx + (endIdx === -1 ? 4 : 5)).replace(/^\n+/, '');
  const entries: Array<{ key: string; value: string }> = [];
  for (const line of block.split('\n')) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    const colon = trimmed.indexOf(':');
    if (colon <= 0) continue;
    const key = trimmed.slice(0, colon).trim();
    const value = trimmed.slice(colon + 1).trim().replace(/^['"]|['"]$/g, '');
    if (key) entries.push({ key, value });
  }
  return { entries, body };
}

export interface SelectionRefreshState<T> {
  displayed: T;
  pending: T | null;
  pendingCount: number;
}

/**
 * Pure state machine protecting active text selections from being wiped by live polls.
 * While `hasSelection` is true, incoming updates queue in `pending` without replacing
 * the displayed snapshot until the user clears selection or explicitly applies updates.
 */
export function receiveLiveSnapshot<T>(
  state: SelectionRefreshState<T>,
  next: T,
  hasSelection: boolean,
): SelectionRefreshState<T> {
  if (!hasSelection) {
    return { displayed: next, pending: null, pendingCount: 0 };
  }
  return {
    displayed: state.displayed,
    pending: next,
    pendingCount: state.pendingCount + 1,
  };
}

export function flushPendingSnapshot<T>(state: SelectionRefreshState<T>): SelectionRefreshState<T> {
  if (state.pending === null) return state;
  return {
    displayed: state.pending,
    pending: null,
    pendingCount: 0,
  };
}
