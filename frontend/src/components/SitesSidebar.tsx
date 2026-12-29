import React, { useMemo } from 'react';
import { Bookmark, Folder, Plus, Server, SlidersHorizontal, X } from 'lucide-react';
import type { Site } from '../types/models';
import { useI18n } from '../i18n';

interface SitesSidebarProps {
  sites: Site[];
  connectedSiteIds: ReadonlySet<string>;
  homeDir: string;
  localBookmarks: string[];
  activeLocalPath?: string;
  onConnectSite: (site: Site) => void;
  onOpenLocalPath: (path: string) => void;
  onAddLocalBookmark: (path: string) => void;
  onRemoveLocalBookmark: (path: string) => void;
  onOpenSiteManager: () => void;
}

function compactLocalLabel(path: string, homeDir: string): string {
  if (!path || path === '/') return '/';
  if (homeDir && path === homeDir) return '~';
  if (homeDir && path.startsWith(homeDir + '/')) {
    return '~/' + path.slice(homeDir.length + 1);
  }
  return path;
}

export const SitesSidebar: React.FC<SitesSidebarProps> = React.memo(({
  sites,
  connectedSiteIds,
  homeDir,
  localBookmarks,
  activeLocalPath,
  onConnectSite,
  onOpenLocalPath,
  onAddLocalBookmark,
  onRemoveLocalBookmark,
  onOpenSiteManager,
}) => {
  const { t } = useI18n();

  const connectedSites = useMemo(
    () => sites.filter((s) => connectedSiteIds.has(s.id)),
    [sites, connectedSiteIds],
  );
  const disconnectedSites = useMemo(
    () => sites.filter((s) => !connectedSiteIds.has(s.id)),
    [sites, connectedSiteIds],
  );

  const canBookmarkActive =
    !!activeLocalPath &&
    activeLocalPath !== homeDir &&
    !localBookmarks.includes(activeLocalPath);

  return (
    <aside className="w-48 shrink-0 bg-[var(--bg-sidebar)] border-r border-[var(--border-subtle)] flex flex-col min-h-0 select-none overflow-hidden">
      <div className="flex-1 overflow-y-auto px-2 py-2.5 space-y-4">
        {/* Connected remote sites */}
        {connectedSites.length > 0 && (
          <section className="space-y-0.5">
            <div className="px-2 pb-1 text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
              {t('sidebarConnected')}
            </div>
            {connectedSites.map((site) => {
              const hasS2S =
                site.allowS2SEphemeralKey ||
                (site.s2sPasswordInitiatorIds && site.s2sPasswordInitiatorIds.length > 0) ||
                !!site.s2sPasswordInitiatorId;
              return (
                <button
                  key={site.id}
                  type="button"
                  onClick={() => onConnectSite(site)}
                  title={`${site.username}@${site.host}:${site.port}`}
                  className="w-full px-2 py-1.5 rounded-md text-left text-xs text-[var(--text-primary)] bg-[var(--bg-elevated)]/60 hover:bg-[var(--bg-elevated)] transition-colors flex items-center justify-between gap-2"
                >
                  <span className="flex items-center gap-2 min-w-0">
                    <span
                      className="w-1.5 h-1.5 rounded-full shrink-0"
                      style={{ backgroundColor: 'var(--status-ok)' }}
                    />
                    <span className="truncate font-medium">{site.name}</span>
                  </span>
                  {hasS2S && (
                    <span className="text-[9px] font-mono text-[var(--text-muted)] shrink-0">S2S</span>
                  )}
                </button>
              );
            })}
          </section>
        )}

        {/* Saved remote sites */}
        <section className="space-y-0.5">
          <div className="px-2 pb-1 flex items-center justify-between">
            <span className="text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
              {t('sidebarSites')}
            </span>
            <button
              type="button"
              onClick={onOpenSiteManager}
              title={t('siteManager')}
              className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors"
            >
              <SlidersHorizontal className="w-3 h-3" />
            </button>
          </div>
          {disconnectedSites.length === 0 && connectedSites.length === 0 ? (
            <div className="px-2 py-2 text-[11px] text-[var(--text-muted)] leading-relaxed">
              {t('sidebarNoSites')}
            </div>
          ) : (
            disconnectedSites.map((site) => (
              <button
                key={site.id}
                type="button"
                onClick={() => onConnectSite(site)}
                title={`${site.username}@${site.host}:${site.port}`}
                className="w-full px-2 py-1.5 rounded-md text-left text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors flex items-center gap-2"
              >
                <Server className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                <span className="truncate">{site.name}</span>
              </button>
            ))
          )}
        </section>

        {/* Local folder bookmarks */}
        <section className="space-y-0.5">
          <div className="px-2 pb-1 flex items-center justify-between">
            <span className="text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
              {t('sidebarLocalBookmarks')}
            </span>
            {canBookmarkActive && activeLocalPath && (
              <button
                type="button"
                onClick={() => onAddLocalBookmark(activeLocalPath)}
                title={t('sidebarAddBookmark')}
                className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors"
              >
                <Plus className="w-3 h-3" />
              </button>
            )}
          </div>
          <button
            type="button"
            onClick={() => onOpenLocalPath(homeDir)}
            title={homeDir}
            className="w-full px-2 py-1.5 rounded-md text-left text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors flex items-center gap-2"
          >
            <Folder className="w-3.5 h-3.5 text-[var(--icon-folder)] shrink-0" />
            <span className="truncate font-mono text-[11px]">~</span>
          </button>
          {localBookmarks.map((path) => (
            <div
              key={path}
              className="group flex items-center rounded-md hover:bg-[var(--bg-hover)] transition-colors"
            >
              <button
                type="button"
                onClick={() => onOpenLocalPath(path)}
                title={path}
                className="flex-1 min-w-0 px-2 py-1.5 text-left text-xs text-[var(--text-secondary)] group-hover:text-[var(--text-primary)] flex items-center gap-2"
              >
                <Bookmark className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                <span className="truncate font-mono text-[11px]">{compactLocalLabel(path, homeDir)}</span>
              </button>
              <button
                type="button"
                onClick={() => onRemoveLocalBookmark(path)}
                title={t('sidebarRemoveBookmark')}
                className="opacity-0 group-hover:opacity-100 p-1 mr-1 rounded text-[var(--text-muted)] hover:text-[var(--status-danger)] transition-opacity"
              >
                <X className="w-3 h-3" />
              </button>
            </div>
          ))}
        </section>
      </div>
    </aside>
  );
});
SitesSidebar.displayName = 'SitesSidebar';
