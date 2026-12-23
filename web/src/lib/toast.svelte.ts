// Global toast notifications. Components push messages through toastSuccess /
// toastError; the Toast.svelte container renders them and auto-dismisses.

export interface ToastItem {
  id: number;
  kind: "success" | "error" | "info";
  message: string;
}

interface TimerEntry {
  timer: ReturnType<typeof setTimeout> | null;
  startedAt: number;
  remainingMs: number;
}

const toasts = $state<ToastItem[]>([]);
const timers = new Map<number, TimerEntry>();
let nextId = 1;

function removeEntry(id: number) {
  const entry = timers.get(id);
  if (entry?.timer !== null && entry?.timer !== undefined) {
    clearTimeout(entry.timer);
  }
  timers.delete(id);
  const index = toasts.findIndex((item) => item.id === id);
  if (index !== -1) {
    toasts.splice(index, 1);
  }
}

function scheduleDismiss(id: number, delayMs: number) {
  const entry = timers.get(id);
  if (!entry) return;
  if (entry.timer !== null) {
    clearTimeout(entry.timer);
  }
  entry.startedAt = Date.now();
  entry.remainingMs = delayMs;
  entry.timer = setTimeout(() => {
    removeEntry(id);
  }, delayMs);
}

function push(kind: ToastItem["kind"], message: string, durationMs = 3200) {
  const id = nextId++;
  toasts.push({ id, kind, message });
  if (toasts.length > 4) {
    const oldest = toasts[0];
    if (oldest) removeEntry(oldest.id);
  }
  timers.set(id, { timer: null, startedAt: Date.now(), remainingMs: durationMs });
  scheduleDismiss(id, durationMs);
}

export function toastSuccess(message: string, durationMs?: number) {
  push("success", message, durationMs);
}

export function toastError(message: string, durationMs = 5500) {
  push("error", message, durationMs);
}

export function dismissToast(id: number) {
  removeEntry(id);
}

export function pauseToast(id: number) {
  const entry = timers.get(id);
  if (!entry || entry.timer === null) return;
  clearTimeout(entry.timer);
  entry.timer = null;
  const elapsed = Date.now() - entry.startedAt;
  entry.remainingMs = Math.max(400, entry.remainingMs - elapsed);
}

export function resumeToast(id: number) {
  const entry = timers.get(id);
  if (!entry || entry.timer !== null) return;
  scheduleDismiss(id, entry.remainingMs);
}

export function toastList(): ToastItem[] {
  return toasts;
}

// Test-only helper: clears all pending toasts.
export function clearToastsForTest() {
  for (const entry of timers.values()) {
    if (entry.timer !== null) clearTimeout(entry.timer);
  }
  timers.clear();
  toasts.length = 0;
}
