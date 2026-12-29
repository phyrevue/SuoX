import type {
  AgentActivityStatus,
  AgentApprovalPrompt,
  AgentAuditEntry,
  AgentPathRule,
  AgentSettings,
  BootstrapInfo,
  CompareRequest,
  CompareSummary,
  ConnectResult,
  DiffEntry,
  DisconnectEvent,
  EditEvent,
  EditSessionInfo,
  EditorCandidate,
  EnqueueRequest,
  Entry,
  FileAssetResult,
  FileDocumentSnapshot,
  FileTailChunk,
  ProgressEvent,
  ReconnectEvent,
  RouteDecision,
  ServerToServerPolicy,
  Site,
  SyncDirection,
  TransferItem,
  TransferTask,
  UpdateInfo,
  WorkspaceCommand,
  WorkspaceCommandAck,
  WorkspaceSnapshot,
} from '../types/models';

interface WailsAppBindings {
  GetBootstrapInfo: () => Promise<BootstrapInfo>;
  CheckForUpdate: () => Promise<UpdateInfo>;
  InstallUpdate: (version: string) => Promise<void>;
  OpenUpdateReleases: () => Promise<void>;
  SetWindowTitle: (title: string) => Promise<void>;
  UnlockVault: (masterPassword: string) => Promise<void>;
  ListSites: () => Promise<Site[]>;
  SaveSite: (site: Site, secret: string) => Promise<Site>;
  DeleteSite: (siteID: string) => Promise<void>;
  ImportSSHConfig: () => Promise<Site[]>;
  ConnectSite: (siteID: string, secretOverride: string) => Promise<ConnectResult>;
  ReconnectSite: (siteID: string) => Promise<ConnectResult>;
  TrustHostKey: (knownHostLine: string) => Promise<void>;
  DisconnectSite: (siteID: string) => Promise<void>;
  ListDir: (endpointID: string, dirPath: string) => Promise<Entry[]>;
  MakeDir: (endpointID: string, parentDir: string, name: string) => Promise<void>;
  CreateFile: (endpointID: string, parentDir: string, name: string) => Promise<void>;
  RenamePath: (endpointID: string, oldPath: string, newName: string) => Promise<void>;
  RemovePath: (endpointID: string, targetPath: string, recursive: boolean) => Promise<void>;
  CompressEntries: (
    endpointID: string,
    dirPath: string,
    names: string[],
    archiveName: string,
    format: string,
  ) => Promise<string>;
  ExtractArchive: (endpointID: string, archivePath: string, intoSubdir: boolean) => Promise<string>;
  EnqueueTransfer: (req: EnqueueRequest) => Promise<TransferTask>;
  SetS2SMaxConcurrent?: (limit: number) => Promise<void>;
  ChooseSnapshotDirectory: (title: string) => Promise<string>;
  ListTasks: () => Promise<TransferTask[]>;
  ListTaskItems: (taskID: string) => Promise<TransferItem[]>;
  PauseTask: (taskID: string) => Promise<void>;
  ResumeTask: (taskID: string) => Promise<void>;
  CancelTask: (taskID: string) => Promise<void>;
  DeleteTask: (taskID: string) => Promise<void>;
  ClearFinishedTasks: () => Promise<void>;
  OpenRemoteEdit: (endpointID: string, remotePath: string, editorCmd: string) => Promise<EditSessionInfo>;
  ListEditSessions: () => Promise<EditSessionInfo[]>;
  StopEditSession: (sessionID: string) => Promise<void>;
  DetectEditors: () => Promise<EditorCandidate[]>;
  ReadFileTail: (endpointID: string, filePath: string, fromOffset: number, maxBytes: number) => Promise<FileTailChunk>;
  ReadFileDocument: (
    endpointID: string,
    filePath: string,
    knownRevision: string,
    maxBytes: number,
    verifyMode: string,
  ) => Promise<FileDocumentSnapshot>;
  ReadFileAsset: (endpointID: string, baseFilePath: string, relAssetPath: string) => Promise<FileAssetResult>;
  CopyText: (text: string) => Promise<void>;
  OpenExternalURL: (rawURL: string) => Promise<void>;
  CompareDirectories: (req: CompareRequest) => Promise<CompareSummary>;
  ExecuteSyncPlan: (
    leftEndpoint: string,
    leftDir: string,
    rightEndpoint: string,
    rightDir: string,
    direction: SyncDirection,
    entries: DiffEntry[],
    preferSnapshotDownload: boolean,
    serverToServer: ServerToServerPolicy,
  ) => Promise<TransferTask[]>;
  PredictTransferRoute: (srcEndpoint: string, dstEndpoint: string) => Promise<RouteDecision>;
  UpdateWorkspaceSnapshot?: (snap: WorkspaceSnapshot) => Promise<WorkspaceSnapshot>;
  AckWorkspaceCommand?: (ack: WorkspaceCommandAck) => Promise<void>;
  ReportWindowFocus?: () => Promise<void>;
  GetAgentSettings?: () => Promise<AgentSettings>;
  SaveAgentSettings?: (settings: AgentSettings) => Promise<AgentSettings>;
  GetAgentStatus?: () => Promise<AgentActivityStatus>;
  TriggerAgentKillSwitch?: () => Promise<AgentSettings>;
  ListAgentPathRules?: (endpointID: string) => Promise<AgentPathRule[]>;
  SaveAgentPathRule?: (rule: AgentPathRule) => Promise<AgentPathRule>;
  DeleteAgentPathRule?: (id: string) => Promise<void>;
  ListAgentAudit?: (limit: number) => Promise<AgentAuditEntry[]>;
  ResolveAgentApproval?: (approvalID: string, decision: string) => Promise<void>;
  GetMCPConfigSnippet?: () => Promise<string>;
}

declare global {
  interface Window {
    go?: {
      main?: {
        App?: WailsAppBindings;
      };
    };
    runtime?: {
      EventsOn: (eventName: string, cb: (...args: unknown[]) => void) => () => void;
    };
  }
}

function app(): WailsAppBindings {
  const b = window.go?.main?.App;
  if (!b) {
    throw new Error('Wails runtime bridge unavailable (launch via suox or wails dev)');
  }
  return b;
}

export const api = {
  getBootstrapInfo: () => app().GetBootstrapInfo(),
  checkForUpdate: () => app().CheckForUpdate(),
  installUpdate: (version: string) => app().InstallUpdate(version),
  openUpdateReleases: () => app().OpenUpdateReleases(),
  setWindowTitle: (title: string) => {
    const b = window.go?.main?.App;
    return b?.SetWindowTitle ? b.SetWindowTitle(title) : Promise.resolve();
  },
  unlockVault: (masterPassword: string) => app().UnlockVault(masterPassword),
  listSites: () => app().ListSites(),
  saveSite: (site: Site, secret: string) => app().SaveSite(site, secret),
  deleteSite: (siteID: string) => app().DeleteSite(siteID),
  importSSHConfig: () => app().ImportSSHConfig(),
  connectSite: (siteID: string, secretOverride = '') => app().ConnectSite(siteID, secretOverride),
  reconnectSite: (siteID: string) => app().ReconnectSite(siteID),
  trustHostKey: (knownHostLine: string) => app().TrustHostKey(knownHostLine),
  disconnectSite: (siteID: string) => app().DisconnectSite(siteID),
  listDir: (endpointID: string, dirPath: string) => app().ListDir(endpointID, dirPath),
  makeDir: (endpointID: string, parentDir: string, name: string) => app().MakeDir(endpointID, parentDir, name),
  createFile: (endpointID: string, parentDir: string, name: string) => app().CreateFile(endpointID, parentDir, name),
  renamePath: (endpointID: string, oldPath: string, newName: string) => app().RenamePath(endpointID, oldPath, newName),
  removePath: (endpointID: string, targetPath: string, recursive: boolean) => app().RemovePath(endpointID, targetPath, recursive),
  compressEntries: (endpointID: string, dirPath: string, names: string[], archiveName: string, format: string) =>
    app().CompressEntries(endpointID, dirPath, names, archiveName, format),
  extractArchive: (endpointID: string, archivePath: string, intoSubdir: boolean) =>
    app().ExtractArchive(endpointID, archivePath, intoSubdir),
  enqueueTransfer: (req: EnqueueRequest) => app().EnqueueTransfer(req),
  setS2SMaxConcurrent: (limit: number) => {
    const b = window.go?.main?.App;
    return b?.SetS2SMaxConcurrent ? b.SetS2SMaxConcurrent(limit) : Promise.resolve();
  },
  chooseSnapshotDirectory: (title: string) => app().ChooseSnapshotDirectory(title),
  listTasks: () => app().ListTasks(),
  listTaskItems: (taskID: string) => app().ListTaskItems(taskID),
  pauseTask: (taskID: string) => app().PauseTask(taskID),
  resumeTask: (taskID: string) => app().ResumeTask(taskID),
  cancelTask: (taskID: string) => app().CancelTask(taskID),
  deleteTask: (taskID: string) => app().DeleteTask(taskID),
  clearFinishedTasks: () => app().ClearFinishedTasks(),
  openRemoteEdit: (endpointID: string, remotePath: string, editorCmd = '') =>
    app().OpenRemoteEdit(endpointID, remotePath, editorCmd),
  listEditSessions: () => app().ListEditSessions(),
  stopEditSession: (sessionID: string) => app().StopEditSession(sessionID),
  detectEditors: () => app().DetectEditors(),
  readFileTail: (endpointID: string, filePath: string, fromOffset: number, maxBytes = 131072) =>
    app().ReadFileTail(endpointID, filePath, fromOffset, maxBytes),
  readFileDocument: (
    endpointID: string,
    filePath: string,
    knownRevision = '',
    maxBytes = 4 * 1024 * 1024,
    verifyMode: 'stat' | 'periodic' | 'force' = 'stat',
  ) => app().ReadFileDocument(endpointID, filePath, knownRevision, maxBytes, verifyMode),
  readFileAsset: (endpointID: string, baseFilePath: string, relAssetPath: string) =>
    app().ReadFileAsset(endpointID, baseFilePath, relAssetPath),
  copyText: async (text: string): Promise<void> => {
    const b = window.go?.main?.App;
    if (b?.CopyText) {
      await b.CopyText(text);
      return;
    }
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return;
    }
    throw new Error('clipboard unavailable');
  },
  openExternalURL: async (rawURL: string): Promise<void> => {
    const b = window.go?.main?.App;
    if (b?.OpenExternalURL) {
      await b.OpenExternalURL(rawURL);
      return;
    }
    window.open(rawURL, '_blank', 'noopener,noreferrer');
  },
  compareDirectories: (req: CompareRequest) => app().CompareDirectories(req),
  executeSyncPlan: (
    leftEndpoint: string,
    leftDir: string,
    rightEndpoint: string,
    rightDir: string,
    direction: SyncDirection,
    entries: DiffEntry[],
    preferSnapshotDownload: boolean,
    serverToServer: ServerToServerPolicy,
  ) => app().ExecuteSyncPlan(leftEndpoint, leftDir, rightEndpoint, rightDir, direction, entries, preferSnapshotDownload, serverToServer),
  predictTransferRoute: (srcEndpoint: string, dstEndpoint: string) =>
    app().PredictTransferRoute(srcEndpoint, dstEndpoint),
  updateWorkspaceSnapshot: (snap: WorkspaceSnapshot) => {
    const b = window.go?.main?.App;
    return b?.UpdateWorkspaceSnapshot ? b.UpdateWorkspaceSnapshot(snap) : Promise.resolve(snap);
  },
  ackWorkspaceCommand: (ack: WorkspaceCommandAck) => {
    const b = window.go?.main?.App;
    return b?.AckWorkspaceCommand ? b.AckWorkspaceCommand(ack) : Promise.resolve();
  },
  reportWindowFocus: () => {
    const b = window.go?.main?.App;
    return b?.ReportWindowFocus ? b.ReportWindowFocus() : Promise.resolve();
  },
  getAgentSettings: () => {
    const b = window.go?.main?.App;
    return b?.GetAgentSettings
      ? b.GetAgentSettings()
      : Promise.resolve({ enabled: false, tier: 'read_only' as const, killGeneration: 0, allowLocal: true });
  },
  saveAgentSettings: (settings: AgentSettings) => app().SaveAgentSettings!(settings),
  getAgentStatus: () => {
    const b = window.go?.main?.App;
    return b?.GetAgentStatus
      ? b.GetAgentStatus()
      : Promise.resolve({
          enabled: false,
          tier: 'read_only' as const,
          killGeneration: 0,
          activeCalls: 0,
          pendingApprovals: [],
        });
  },
  triggerAgentKillSwitch: () => app().TriggerAgentKillSwitch!(),
  listAgentPathRules: (endpointID = '') => {
    const b = window.go?.main?.App;
    return b?.ListAgentPathRules ? b.ListAgentPathRules(endpointID) : Promise.resolve([]);
  },
  saveAgentPathRule: (rule: AgentPathRule) => app().SaveAgentPathRule!(rule),
  deleteAgentPathRule: (id: string) => app().DeleteAgentPathRule!(id),
  listAgentAudit: (limit = 50) => {
    const b = window.go?.main?.App;
    return b?.ListAgentAudit ? b.ListAgentAudit(limit) : Promise.resolve([]);
  },
  resolveAgentApproval: (approvalID: string, decision: string) =>
    app().ResolveAgentApproval!(approvalID, decision),
  getMCPConfigSnippet: () => {
    const b = window.go?.main?.App;
    return b?.GetMCPConfigSnippet ? b.GetMCPConfigSnippet() : Promise.resolve('');
  },

  onTransferProgress: (cb: (ev: ProgressEvent) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('transfer:progress', (data: unknown) => {
      cb(data as ProgressEvent);
    });
  },
  onTransferSync: (cb: () => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('transfer:sync', () => {
      cb();
    });
  },
  onEditEvent: (cb: (ev: EditEvent) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('edit:event', (data: unknown) => {
      cb(data as EditEvent);
    });
  },
  onSiteDisconnected: (cb: (ev: DisconnectEvent) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('site:disconnected', (data: unknown) => {
      cb(data as DisconnectEvent);
    });
  },
  onSiteReconnected: (cb: (ev: ReconnectEvent) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('site:reconnected', (data: unknown) => {
      cb(data as ReconnectEvent);
    });
  },
  onWorkspaceCommand: (cb: (cmd: WorkspaceCommand) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('workspace:command', (data: unknown) => {
      cb(data as WorkspaceCommand);
    });
  },
  onAgentStatus: (cb: (status: AgentActivityStatus) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('agent:status', (data: unknown) => {
      cb(data as AgentActivityStatus);
    });
  },
  onAgentApproval: (cb: (prompt: AgentApprovalPrompt) => void): (() => void) => {
    if (!window.runtime?.EventsOn) {
      return () => {};
    }
    return window.runtime.EventsOn('agent:approval', (data: unknown) => {
      cb(data as AgentApprovalPrompt);
    });
  },
};
