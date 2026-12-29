export type AuthType = 'password' | 'key' | 'agent';

export interface Site {
  id: string;
  name: string;
  groupName: string;
  host: string;
  port: number;
  username: string;
  authType: AuthType;
  keyPath: string;
  defaultRemoteDir: string;
  allowS2SEphemeralKey: boolean;
  s2sPasswordInitiatorId?: string;
  s2sPasswordInitiatorIds?: string[];
  conservativeMove: boolean;
  sftpCopyFullHash: boolean;
  agentOptIn?: boolean;
  createdAt?: number;
  updatedAt?: number;
}

export interface Entry {
  name: string;
  path: string;
  isDir: boolean;
  isSymlink: boolean;
  linkTarget?: string;
  size: number;
  mode: number;
  modTimeUnix: number;
}

export type TaskKind = 'copy' | 'move';
export type ConflictPolicy = 'resume' | 'overwrite' | 'skip' | 'rename';
export type RouteMode = 'local' | 'sftp' | 'same_host' | 'same_host_copy' | 's2s_push' | 's2s_pull' | 'relay';
export type ItemState =
  | 'pending'
  | 'transferring'
  | 'verifying'
  | 'committing'
  | 'target_committed'
  | 'quarantining_source'
  | 'deleting_source'
  | 'done'
  | 'completed_source_retained'
  | 'completed_source_changed'
  | 'paused'
  | 'failed'
  | 'canceled';

export interface TransferTask {
  id: string;
  kind: TaskKind;
  srcEndpoint: string;
  dstEndpoint: string;
  srcPath: string;
  dstPath: string;
  isDir: boolean;
  snapshotDownload?: boolean;
  conflictPolicy: ConflictPolicy;
  routeMode: RouteMode;
  state: ItemState;
  totalBytes: number;
  transferredBytes: number;
  errorMsg: string;
  running?: boolean;
  createdAt: number;
  updatedAt: number;
}

export interface TransferItem {
  id: string;
  taskId: string;
  relPath: string;
  srcPath: string;
  dstPath: string;
  isDir: boolean;
  skipped: boolean;
  stagePath: string;
  backupPath: string;
  quarantinePath: string;
  state: ItemState;
  verifyMode: string;
  sourceSize: number;
  sourceMtime: number;
  sourceSampleHash: string;
  expectedDigest: string;
  committedOffset: number;
  conflictPolicy: ConflictPolicy;
  routeMode: RouteMode;
  errorMsg: string;
  updatedAt: number;
}

export interface ProgressEvent {
  taskId: string;
  itemId?: string;
  state: ItemState;
  routeMode: RouteMode;
  transferredBytes: number;
  totalBytes: number;
  bytesPerSec: number;
  message?: string;
}

export interface HostKeyError {
  status: 'untrusted' | 'mismatch';
  host: string;
  port: number;
  keyType: string;
  fingerprint: string;
  authorizedKey: string;
  knownHostLine: string;
}

export interface ConnectResult {
  connected: boolean;
  endpointId?: string;
  initialDir?: string;
  execSupported: boolean;
  remoteHashCmd?: string;
  hostKeyPrompt?: HostKeyError;
  error?: string;
}

export interface BootstrapInfo {
  appVersion: string;
  homeDir: string;
  vaultMode: 'system_keyring' | 'local_vault' | '';
  vaultUnlocked: boolean;
  hasVaultFile: boolean;
  sites: Site[];
  tasks: TransferTask[];
  initError?: string;
}

export interface UpdateInfo {
  latestVersion: string;
  available: boolean;
  installPath?: string;
}

export interface EnqueueRequest {
  kind: TaskKind;
  srcEndpoint: string;
  dstEndpoint: string;
  srcPath: string;
  dstDir: string;
  conflictPolicy: ConflictPolicy;
  snapshotDownload?: boolean;
  preferSnapshotDownload?: boolean;
  serverToServer?: ServerToServerPolicy;
}

export interface ServerToServerPolicy {
  disabled: boolean;
  minBytes: number;
  maxConcurrent?: number;
}

export type SortKey = 'name' | 'size' | 'mtime';

export interface PaneTab {
  id: string;
  title: string;
  endpointId: string; // "local" or "sftp:<siteID>"
  siteId?: string;
  path: string;
  history: string[];
  historyIndex: number;
  entries: Entry[];
  loading: boolean;
  error?: string;
  showHidden: boolean;
  filter: string;
  sortBy: SortKey;
  sortAsc: boolean;
  selectedPaths: string[];
  focusedIndex: number;
}

export interface EditSessionInfo {
  id: string;
  endpointId: string;
  remotePath: string;
  localPath: string;
  lastSyncAt: number;
  syncCount: number;
}

export interface EditorCandidate {
  name: string;
  command: string;
  category?: 'editor' | 'app';
}

export interface FileTailChunk {
  content: string;
  offset: number;
  size: number;
  reset: boolean;
  truncated: boolean;
  binary: boolean;
}

export interface FileDocumentSnapshot {
  content: string;
  revision: string;
  size: number;
  modTimeUnix: number;
  binary: boolean;
  truncated: boolean;
  unchanged: boolean;
  verifyMode?: string;
}

export interface FileAssetResult {
  mimeType: string;
  dataBase64: string;
  size: number;
}

export interface EditEvent {
  sessionId: string;
  endpointId: string;
  remotePath: string;
  localPath: string;
  status: 'downloading' | 'opened' | 'syncing' | 'synced' | 'error' | 'closed';
  message?: string;
  downloadedBytes?: number;
  totalBytes?: number;
  updatedAt: number;
}

export interface DisconnectEvent {
  siteID: string;
}

export interface ReconnectEvent {
  siteID: string;
  resumed: number;
}

export type DiffStatus = 'same' | 'left_only' | 'right_only' | 'left_newer' | 'right_newer' | 'different';
export type SyncDirection = 'left_to_right' | 'right_to_left' | 'bidirectional';

export interface DiffEntry {
  relPath: string;
  isDir: boolean;
  typeConflict: boolean;
  status: DiffStatus;
  leftPath?: string;
  rightPath?: string;
  leftSize: number;
  rightSize: number;
  leftModTime: number;
  rightModTime: number;
  suggestedAction: string;
}

export interface CompareRequest {
  leftEndpoint: string;
  leftDir: string;
  rightEndpoint: string;
  rightDir: string;
  recursive: boolean;
  includeHidden: boolean;
  compareHash?: boolean;
}

export interface CompareSummary {
  total: number;
  same: number;
  leftOnly: number;
  rightOnly: number;
  leftNewer: number;
  rightNewer: number;
  different: number;
  entries: DiffEntry[];
}

export interface RouteDecision {
  routeMode: RouteMode;
  reason: string;
}

export type ThemeName = 'dark' | 'light' | 'catppuccin' | 'nord';

export type OptionalColumnKey = 'size' | 'perms' | 'mtime';

export interface TableColumnConfig {
  visible: Record<OptionalColumnKey, boolean>;
  widths: Record<OptionalColumnKey, number>;
}

export interface WorkspacePaneTabSummary {
  id: string;
  title: string;
  endpointId: string;
  siteId?: string;
  path: string;
  selectedPaths: string[];
  loading: boolean;
  error?: string;
}

export interface WorkspaceLiveViewSummary {
  endpointId: string;
  path: string;
  name: string;
}

export interface WorkspaceSnapshot {
  revision: number;
  windowId?: string;
  activeSide: 'left' | 'right';
  leftActiveId: string;
  rightActiveId: string;
  leftTabs: WorkspacePaneTabSummary[];
  rightTabs: WorkspacePaneTabSummary[];
  liveView?: WorkspaceLiveViewSummary;
}

export interface WorkspaceCommand {
  commandId: string;
  baseRevision?: number;
  action:
    | 'navigate_pane'
    | 'open_tab'
    | 'close_tab'
    | 'select_paths'
    | 'open_live_view'
    | 'close_live_view'
    | 'focus_pane';
  side?: 'left' | 'right';
  tabId?: string;
  endpointId?: string;
  siteId?: string;
  path?: string;
  paths?: string[];
}

export interface WorkspaceCommandAck {
  commandId: string;
  ok: boolean;
  revision: number;
  snapshot?: WorkspaceSnapshot;
  errorCode?: string;
  error?: string;
}

export type AgentTier = 'read_only' | 'read_transfer' | 'full_approval';

export interface AgentSettings {
  enabled: boolean;
  tier: AgentTier;
  killGeneration: number;
  pinnedWindowId?: string;
  allowLocal: boolean;
  updatedAt?: number;
}

export interface AgentPathRule {
  id: string;
  endpointId: string;
  pathPrefix: string;
  opMask: 'r' | 'rw';
  enabled: boolean;
  createdAt?: number;
  updatedAt?: number;
}

export interface AgentApprovalPrompt {
  id: string;
  requester: string;
  toolName: string;
  targetWindowId: string;
  endpointId: string;
  pathSummary: string;
  riskLevel: string;
  details?: Record<string, unknown>;
  deadlineUnix: number;
}

export interface AgentActivityStatus {
  enabled: boolean;
  tier: AgentTier;
  killGeneration: number;
  activeCalls: number;
  lastClient?: string;
  lastTool?: string;
  lastActivityUnix?: number;
  pendingApprovals: AgentApprovalPrompt[];
}

export interface AgentAuditEntry {
  id: string;
  ts: number;
  clientName: string;
  toolName: string;
  endpointId: string;
  pathSummary: string;
  argsHash: string;
  policyResult: string;
  approvalId?: string;
  outcome: string;
  errorCode?: string;
  durationMs: number;
}
