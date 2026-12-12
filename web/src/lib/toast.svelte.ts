import { untrack } from 'svelte';

export type ToastKind = 'success' | 'error' | 'info';

export interface ToastItem {
  id: number;
  kind: ToastKind;
  message: string;
  durationMs: number;
}

const DEFAULT_DURATION_MS: Record<ToastKind, number> = {
  success: 5000,
  info: 5000,
  error: 10000,
};

const MAX_TOASTS = 5;

let items = $state<ToastItem[]>([]);
let nextId = 1;
const timers = new Map<number, ReturnType<typeof setTimeout>>();

function clearTimer(id: number) {
  const t = timers.get(id);
  if (t !== undefined) {
    clearTimeout(t);
    timers.delete(id);
  }
}

function scheduleDismiss(id: number, durationMs: number) {
  clearTimer(id);
  if (durationMs <= 0) return;
  const t = setTimeout(() => {
    dismiss(id);
  }, durationMs);
  timers.set(id, t);
}

function dismiss(id: number) {
  clearTimer(id);
  items = items.filter((item) => item.id !== id);
}

function pushToast(kind: ToastKind, message: string, durationMs = DEFAULT_DURATION_MS[kind]) {
  const msg = message.trim();
  if (!msg) return;

  untrack(() => {
    const existing = items.find((item) => item.kind === kind && item.message === msg);
    if (existing) {
      scheduleDismiss(existing.id, durationMs);
      return;
    }

    const id = nextId++;
    const nextItem: ToastItem = { id, kind, message: msg, durationMs };
    let nextList = [...items, nextItem];
    if (nextList.length > MAX_TOASTS) {
      const removed = nextList.slice(0, nextList.length - MAX_TOASTS);
      for (const r of removed) {
        clearTimer(r.id);
      }
      nextList = nextList.slice(nextList.length - MAX_TOASTS);
    }
    items = nextList;
    scheduleDismiss(id, durationMs);
  });
}

function pause(id: number) {
  clearTimer(id);
}

function resume(id: number) {
  const item = items.find((i) => i.id === id);
  if (item) {
    scheduleDismiss(item.id, item.durationMs);
  }
}

export const toast = {
  get items(): ToastItem[] {
    return items;
  },
  success(message: string, durationMs?: number) {
    pushToast('success', message, durationMs);
  },
  error(message: string, durationMs?: number) {
    pushToast('error', message, durationMs);
  },
  info(message: string, durationMs?: number) {
    pushToast('info', message, durationMs);
  },
  dismiss,
  pause,
  resume,
};
