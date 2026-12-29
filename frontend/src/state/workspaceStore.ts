import type {
  Entry,
  PaneTab,
  Site,
  WorkspaceCommand,
  WorkspaceCommandAck,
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

export interface AuthoritativeWorkspaceState {
  revision: number;
  activeSide: 'left' | 'right';
  leftActiveId: string;
  rightActiveId: string;
  leftTabs: PaneTab[];
  rightTabs: PaneTab[];
  liveView: { tab: PaneTab; entry: Entry } | null;
}

export function buildWorkspaceSnapshot(args: AuthoritativeWorkspaceState): WorkspaceSnapshot {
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
 * Bounded deduplication cache storing the exact recorded ACK per commandId.
 * Commands are recorded ONLY after computing their outcome so retries return
 * the original result and failed/unprocessed IDs are never prematurely masked.
 */
export class WorkspaceCommandDeduper {
  private results = new Map<string, WorkspaceCommandAck>();
  private order: string[] = [];

  has(commandId: string): boolean {
    return !!commandId && this.results.has(commandId);
  }

  get(commandId: string): WorkspaceCommandAck | undefined {
    if (!commandId) return undefined;
    return this.results.get(commandId);
  }

  record(commandId: string, ack: WorkspaceCommandAck): void {
    if (!commandId) return;
    if (!this.results.has(commandId)) {
      this.order.push(commandId);
      if (this.order.length > MAX_SEEN_COMMANDS) {
        const oldest = this.order.shift();
        if (oldest) this.results.delete(oldest);
      }
    }
    this.results.set(commandId, ack);
  }

  /** @deprecated Prefer `record(commandId, ack)` */
  mark(commandId: string): void {
    this.record(commandId, { commandId, ok: true, revision: 0 });
  }
}

/**
 * Serializes and coalesces `updateWorkspaceSnapshot` RPCs in strictly increasing
 * revision order so out-of-order async resolutions cannot regress backend state.
 */
export class WorkspaceSnapshotPusher {
  private readonly send: (snap: WorkspaceSnapshot) => Promise<unknown>;
  private inFlight = false;
  private lastAcceptedRevision = -1;
  private pending: WorkspaceSnapshot | null = null;
  private idleWaiters: Array<() => void> = [];

  constructor(send: (snap: WorkspaceSnapshot) => Promise<unknown>) {
    this.send = send;
  }

  enqueue(snap: WorkspaceSnapshot): void {
    if (snap.revision <= this.lastAcceptedRevision) {
      return;
    }
    this.lastAcceptedRevision = snap.revision;
    this.pending = snap;
    if (!this.inFlight) {
      void this.flush();
    }
  }

  flushIdle(): Promise<void> {
    if (!this.inFlight && this.pending === null) {
      return Promise.resolve();
    }
    return new Promise((resolve) => {
      this.idleWaiters.push(resolve);
    });
  }

  private async flush(): Promise<void> {
    this.inFlight = true;
    try {
      while (this.pending !== null) {
        const next = this.pending;
        this.pending = null;
        try {
          await this.send(next);
        } catch {
          // Swallow transport error; newer snapshots will supersede.
        }
      }
    } finally {
      this.inFlight = false;
      const waiters = this.idleWaiters;
      this.idleWaiters = [];
      for (const w of waiters) w();
    }
  }
}

export type WorkspaceSideEffect =
  | { kind: 'none' }
  | { kind: 'navigate'; side: 'left' | 'right'; tabId: string; path: string }
  | { kind: 'connect_site'; side: 'left' | 'right'; site: Site }
  | { kind: 'load_local_tab'; side: 'left' | 'right'; tab: PaneTab; path: string }
  | { kind: 'close_tab'; side: 'left' | 'right'; tabId: string }
  | { kind: 'select_paths'; side: 'left' | 'right'; tabId: string; paths: string[] }
  | { kind: 'set_live_view'; liveView: { tab: PaneTab; entry: Entry } | null };

export interface WorkspaceCommandOutcome {
  nextState: AuthoritativeWorkspaceState;
  ack: WorkspaceCommandAck;
  sideEffect: WorkspaceSideEffect;
}

export interface WorkspaceCommandHelpers {
  sites: Site[];
  homeDir: string;
  localTitle: string;
  makeLocalTab: (path: string) => PaneTab;
}

/**
 * Pure, synchronous state transition for incoming workspace commands.
 * Derives every next state directly from the previous authoritative state so
 * rapid sequential commands before a React commit never lose earlier mutations.
 */
export function applyWorkspaceCommand(
  state: AuthoritativeWorkspaceState,
  cmd: WorkspaceCommand,
  helpers: WorkspaceCommandHelpers,
): WorkspaceCommandOutcome {
  const fail = (errorCode: string, error: string): WorkspaceCommandOutcome => ({
    nextState: state,
    ack: {
      commandId: cmd.commandId,
      ok: false,
      revision: state.revision,
      errorCode,
      error,
    },
    sideEffect: { kind: 'none' },
  });

  if (cmd.baseRevision && cmd.baseRevision > 0 && cmd.baseRevision !== state.revision) {
    return fail(
      'conflict',
      `workspace revision mismatch: expected ${cmd.baseRevision}, current ${state.revision}`,
    );
  }

  const side: 'left' | 'right' =
    cmd.side === 'left' || cmd.side === 'right' ? cmd.side : state.activeSide;
  const curList = side === 'left' ? state.leftTabs : state.rightTabs;
  const curActiveId = side === 'left' ? state.leftActiveId : state.rightActiveId;
  const targetTab =
    (cmd.tabId ? curList.find((x) => x.id === cmd.tabId) : undefined) ??
    curList.find((x) => x.id === curActiveId) ??
    curList[0];

  const succeed = (
    overrides: Partial<Omit<AuthoritativeWorkspaceState, 'revision'>>,
    sideEffect: WorkspaceSideEffect,
  ): WorkspaceCommandOutcome => {
    const nextState: AuthoritativeWorkspaceState = {
      revision: state.revision + 1,
      activeSide: overrides.activeSide ?? state.activeSide,
      leftActiveId: overrides.leftActiveId ?? state.leftActiveId,
      rightActiveId: overrides.rightActiveId ?? state.rightActiveId,
      leftTabs: overrides.leftTabs ?? state.leftTabs,
      rightTabs: overrides.rightTabs ?? state.rightTabs,
      liveView: 'liveView' in overrides ? (overrides.liveView ?? null) : state.liveView,
    };
    const snapshot = buildWorkspaceSnapshot(nextState);
    return {
      nextState,
      ack: {
        commandId: cmd.commandId,
        ok: true,
        revision: nextState.revision,
        snapshot,
      },
      sideEffect,
    };
  };

  switch (cmd.action) {
    case 'focus_pane':
      return succeed({ activeSide: side }, { kind: 'none' });

    case 'navigate_pane': {
      if (!targetTab || !cmd.path) {
        return fail('invalid_request', 'navigate_pane requires an active tab and path');
      }
      const updatedList = curList.map((x) =>
        x.id === targetTab.id ? { ...x, path: cmd.path! } : x,
      );
      return succeed(
        {
          activeSide: side,
          leftTabs: side === 'left' ? updatedList : state.leftTabs,
          rightTabs: side === 'right' ? updatedList : state.rightTabs,
        },
        { kind: 'navigate', side, tabId: targetTab.id, path: cmd.path },
      );
    }

    case 'open_tab': {
      if (cmd.siteId || (cmd.endpointId && cmd.endpointId.startsWith('sftp:'))) {
        const siteId = cmd.siteId || cmd.endpointId!.slice(5);
        const site = helpers.sites.find((s) => s.id === siteId);
        if (!site) {
          return fail('site_not_found', `site ${siteId} not found`);
        }
        const nextSite = cmd.path ? { ...site, defaultRemoteDir: cmd.path } : site;
        return succeed({ activeSide: side }, { kind: 'connect_site', side, site: nextSite });
      }
      const targetPath = cmd.path || helpers.homeDir || '/';
      const nt = helpers.makeLocalTab(targetPath);
      const nextList = [...curList, nt];
      return succeed(
        {
          activeSide: side,
          leftTabs: side === 'left' ? nextList : state.leftTabs,
          rightTabs: side === 'right' ? nextList : state.rightTabs,
          leftActiveId: side === 'left' ? nt.id : state.leftActiveId,
          rightActiveId: side === 'right' ? nt.id : state.rightActiveId,
        },
        { kind: 'load_local_tab', side, tab: nt, path: targetPath },
      );
    }

    case 'close_tab': {
      if (!targetTab) {
        return fail('invalid_request', 'no tab to close');
      }
      if (curList.length <= 1) {
        return fail('cannot_close_last_tab', 'cannot close the last remaining tab in a pane');
      }
      const idx = curList.findIndex((x) => x.id === targetTab.id);
      const nextList = curList.filter((x) => x.id !== targetTab.id);
      const nextActiveId =
        curActiveId === targetTab.id ? nextList[Math.min(idx, nextList.length - 1)].id : curActiveId;
      return succeed(
        {
          leftTabs: side === 'left' ? nextList : state.leftTabs,
          rightTabs: side === 'right' ? nextList : state.rightTabs,
          leftActiveId: side === 'left' ? nextActiveId : state.leftActiveId,
          rightActiveId: side === 'right' ? nextActiveId : state.rightActiveId,
        },
        { kind: 'close_tab', side, tabId: targetTab.id },
      );
    }

    case 'select_paths': {
      if (!targetTab) {
        return fail('invalid_request', 'no active tab');
      }
      const paths = Array.isArray(cmd.paths) ? [...cmd.paths] : [];
      const nextList = curList.map((x) =>
        x.id === targetTab.id
          ? { ...x, selectedPaths: paths, focusedIndex: paths.length > 0 ? 0 : -1 }
          : x,
      );
      return succeed(
        {
          leftTabs: side === 'left' ? nextList : state.leftTabs,
          rightTabs: side === 'right' ? nextList : state.rightTabs,
        },
        { kind: 'select_paths', side, tabId: targetTab.id, paths },
      );
    }

    case 'open_live_view': {
      if (!cmd.path) {
        return fail('invalid_request', 'open_live_view requires path');
      }
      const epId = cmd.endpointId || targetTab?.endpointId || 'local';
      const matchedTab =
        [...state.leftTabs, ...state.rightTabs].find((x) => x.endpointId === epId) ??
        targetTab ??
        helpers.makeLocalTab(helpers.homeDir || '/');
      const syntheticTab: PaneTab =
        matchedTab.endpointId === epId
          ? matchedTab
          : {
              ...matchedTab,
              endpointId: epId,
              title:
                epId === 'local'
                  ? helpers.localTitle
                  : helpers.sites.find((s) => `sftp:${s.id}` === epId)?.name ?? epId,
            };
      const cleaned = cmd.path.replace(/\/+$/, '');
      const baseName = cleaned.slice(cleaned.lastIndexOf('/') + 1) || cleaned;
      const existingEntry = syntheticTab.entries.find((e) => e.path === cmd.path);
      const liveEntry: Entry = existingEntry ?? {
        name: baseName,
        path: cmd.path,
        isDir: false,
        isSymlink: false,
        size: 0,
        mode: 0o644,
        modTimeUnix: 0,
      };
      const nextLive = { tab: syntheticTab, entry: liveEntry };
      return succeed({ liveView: nextLive }, { kind: 'set_live_view', liveView: nextLive });
    }

    case 'close_live_view':
      return succeed({ liveView: null }, { kind: 'set_live_view', liveView: null });

    default:
      return fail('invalid_action', `unsupported workspace action: ${cmd.action}`);
  }
}

export function isValidWorkspaceCommand(cmd: unknown): cmd is WorkspaceCommand {
  if (!cmd || typeof cmd !== 'object') return false;
  const c = cmd as Partial<WorkspaceCommand>;
  return typeof c.commandId === 'string' && c.commandId.length > 0 && typeof c.action === 'string';
}

/**
 * Redacts query secrets/tokens and bounds display length for Audit Log summaries.
 */
export function redactAuditSummary(raw: string, maxLen = 120): string {
  if (!raw) return '';
  const scrubbed = raw
    .replace(/(token|password|passwd|secret|key|auth)=([^&\s]+)/gi, '$1=[REDACTED]')
    .replace(/([A-Za-z0-9+/]{36,}={0,2})/g, '[REDACTED]');
  if (scrubbed.length <= maxLen) return scrubbed;
  return scrubbed.slice(0, maxLen - 1) + '…';
}
