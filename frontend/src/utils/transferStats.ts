import { RUNNING_STATES, TERMINAL_STATES } from '../constants/states.ts';
import type { TransferTask } from '../types/models';

export type TransferSpeedTask = Pick<TransferTask, 'id' | 'state' | 'running'>;

// Only treat a task as actively running when backend reports running=true;
// stale persisted tasks offer direct Resume and must not contribute to speed.
export function isTaskRunning(task: Pick<TransferTask, 'state' | 'running'>): boolean {
  return !TERMINAL_STATES.has(task.state) && RUNNING_STATES.has(task.state) && task.running === true;
}

export function sumActiveTransferSpeed(
  tasks: ReadonlyArray<TransferSpeedTask>,
  speeds: Readonly<Record<string, number>>,
): number {
  let total = 0;
  for (const task of tasks) {
    if (!isTaskRunning(task)) continue;
    const bps = speeds[task.id];
    if (Number.isFinite(bps) && bps > 0) {
      total += bps;
    }
  }
  return total;
}

export function pruneTransferSpeeds(
  tasks: ReadonlyArray<TransferSpeedTask>,
  speeds: Readonly<Record<string, number>>,
): Record<string, number> {
  const next: Record<string, number> = {};
  let kept = 0;
  for (const task of tasks) {
    if (!isTaskRunning(task)) continue;
    if (Object.prototype.hasOwnProperty.call(speeds, task.id)) {
      const bps = speeds[task.id];
      if (Number.isFinite(bps) && bps > 0) {
        next[task.id] = bps;
        kept++;
      }
    }
  }
  if (kept === Object.keys(speeds).length) {
    return speeds as Record<string, number>;
  }
  return next;
}
