import type {
  Entry,
  PaneTab,
  WorkspaceCommand,
  WorkspacePaneTabSummary,
  WorkspaceSnapshot,
} from '../types/models';

const MAX_SEEN_COMMANDS = 128;

export function summarizePaneTab(tab: PaneTab): WorkspacePaneTabSummary {
  return {
    id: tab.id,
    title: tab.title,
    endpointId: tab.endpointId,
    siteId: tab.siteId,
    path: tab.path,
    selectedPaths: tab.selectedPaths,
    loading: tab.loading,
    error: tab.error,
  };
}

export function buildWorkspaceSnapshot(args: {
  revision: number;
  activeSide: 'left' | 'right';
  leftActiveId: string;
  rightActiveId: string;
  leftTabs: PaneTab[];
  rightTabs: PaneTab[];
  liveView: { tab: PaneTab; entry: Entry } | null;
}): WorkspaceSnapshot {
  return {
    revision: args.revision,
    activeSide: args.activeSide,
    leftActiveId: args.leftActiveId,
    rightActiveId: args.rightActiveId,
    leftTabs: args.leftTabs.map(summarizePaneTab),
    rightTabs: args.rightTabs.map(summarizePaneTab),
    liveView: args.liveView
      ? {
          endpointId: args.liveView.tab.endpointId,
          path: args.liveView.entry.path,
          name: args.liveView.entry.name,
        }
      : undefined,
  };
}

/**
 * Bounded deduplication tracker so duplicate workspace:command deliveries are
 * safely acknowledged idempotently without repeating UI mutations.
 */
export class WorkspaceCommandDeduper {
  private seen = new Set<string>();
  private order: string[] = [];

  has(commandId: string): boolean {
    return !!commandId && this.seen.has(commandId);
  }

  mark(commandId: string): void {
    if (!commandId || this.seen.has(commandId)) return;
    this.seen.add(commandId);
    this.order.push(commandId);
    if (this.order.length > MAX_SEEN_COMMANDS) {
      const oldest = this.order.shift();
      if (oldest) this.seen.delete(oldest);
    }
  }
}

export function isValidWorkspaceCommand(cmd: unknown): cmd is WorkspaceCommand {
  if (!cmd || typeof cmd !== 'object') return false;
  const c = cmd as Partial<WorkspaceCommand>;
  return typeof c.commandId === 'string' && c.commandId.length > 0 && typeof c.action === 'string';
}
