import { useSyncExternalStore } from 'react';
import { api } from '../api/bridge';
import { STOPPED_STATES } from '../constants/states';
import type { ProgressEvent, TransferTask } from '../types/models';
import { createLatestRequests } from '../utils/latestRequest';
import { pruneTransferSpeeds } from '../utils/transferStats';

// Transfer progress arrives per item several times per second. Keeping it in a
// module store (instead of App state) lets the file panes stay untouched while
// the queue drawer re-renders, and coalesces bursts into one render per frame.
let tasks: TransferTask[] = [];
let speeds: Record<string, number> = {};
const listeners = new Set<() => void>();
const requests = createLatestRequests();

function notify() {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

const pendingEvents = new Map<string, ProgressEvent>();
let flushHandle: number | null = null;
let lastUnknownRefreshAt = 0;

function flushProgress() {
  flushHandle = null;
  if (pendingEvents.size === 0) return;
  const events = [...pendingEvents.values()];
  pendingEvents.clear();

  let nextTasks = tasks;
  let nextSpeeds = speeds;
  let updated = false;
  let unknownTaskSeen = false;
  for (const ev of events) {
    const index = nextTasks.findIndex((x) => x.id === ev.taskId);
    if (index < 0) {
      unknownTaskSeen = true;
      continue;
    }
    const stopped = STOPPED_STATES.has(ev.state);
    nextSpeeds = { ...nextSpeeds, [ev.taskId]: stopped ? 0 : ev.bytesPerSec || 0 };
    const current = nextTasks[index];
    nextTasks = nextTasks.slice();
    nextTasks[index] = {
      ...current,
      state: ev.state,
      running: !stopped,
      routeMode: ev.routeMode || current.routeMode,
      transferredBytes: ev.transferredBytes ?? current.transferredBytes,
      totalBytes: ev.totalBytes || current.totalBytes,
      errorMsg: ev.message ?? current.errorMsg,
    };
    updated = true;
  }
  if (updated) {
    tasks = nextTasks;
    speeds = nextSpeeds;
    notify();
  }
  if (unknownTaskSeen) {
    const now = Date.now();
    if (now - lastUnknownRefreshAt >= 300) {
      lastUnknownRefreshAt = now;
      void transferStore.refresh();
    }
  }
}

export const transferStore = {
  subscribe,
  getTasks: () => tasks,
  getSpeeds: () => speeds,

  setTasks(next: TransferTask[]) {
    tasks = next;
    speeds = pruneTransferSpeeds(next, speeds);
    notify();
  },

  prepend(task: TransferTask) {
    const filtered = tasks.filter((x) => x.id !== task.id);
    tasks = [{ ...task, running: true }, ...filtered];
    notify();
  },

  applyProgress(ev: ProgressEvent) {
    pendingEvents.set(ev.taskId, ev);
    if (flushHandle !== null) return;
    flushHandle = requestAnimationFrame(flushProgress);
  },

  async refresh() {
    const isLatest = requests.start('tasks');
    try {
      const list = await api.listTasks();
      if (isLatest()) transferStore.setTasks(list ?? []);
    } catch {
      // Ignore refresh failure if the backend is closing.
    }
  },
};

export function useTransferTasks(): TransferTask[] {
  return useSyncExternalStore(subscribe, transferStore.getTasks);
}

export function useTransferSpeeds(): Record<string, number> {
  return useSyncExternalStore(subscribe, transferStore.getSpeeds);
}
