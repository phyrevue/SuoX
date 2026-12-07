import type { ItemState } from '../types/models';

// Finished for good: no resume/cancel actions left.
export const TERMINAL_STATES: ReadonlySet<ItemState> = new Set([
  'done',
  'canceled',
  'completed_source_changed',
  'completed_source_retained',
]);

// Target committed (source may still need attention): refresh panes.
export const COMPLETED_STATES: ReadonlySet<ItemState> = new Set([
  'done',
  'completed_source_changed',
  'completed_source_retained',
]);

// Not transferring right now (includes resumable paused/failed).
export const STOPPED_STATES: ReadonlySet<ItemState> = new Set([
  'done',
  'failed',
  'canceled',
  'paused',
  'completed_source_changed',
  'completed_source_retained',
]);

export const RUNNING_STATES: ReadonlySet<ItemState> = new Set([
  'pending',
  'transferring',
  'verifying',
  'committing',
  'target_committed',
  'quarantining_source',
  'deleting_source',
]);

export const ISSUE_STATES: ReadonlySet<ItemState> = new Set([
  'failed',
  'completed_source_changed',
  'completed_source_retained',
]);
