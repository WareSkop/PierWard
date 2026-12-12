export type ThemeMode = 'dark' | 'light';

const STORAGE_KEY = 'pierward-theme';

function readInitialTheme(): ThemeMode {
  if (typeof window === 'undefined') return 'dark';
  try {
    const saved = localStorage.getItem(STORAGE_KEY);
    if (saved === 'light' || saved === 'dark') return saved;
  } catch {
    // ignore storage errors
  }
  return 'dark';
}

function applyTheme(mode: ThemeMode) {
  if (typeof document === 'undefined') return;
  const root = document.documentElement;
  root.classList.remove('dark', 'light');
  root.classList.add(mode);
  root.style.colorScheme = mode;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) {
    meta.setAttribute('content', mode === 'dark' ? '#0B1120' : '#F8FAFC');
  }
  try {
    localStorage.setItem(STORAGE_KEY, mode);
  } catch {
    // ignore storage errors
  }
}

let current = $state<ThemeMode>(readInitialTheme());
applyTheme(current);

export const theme = {
  get current() {
    return current;
  },
  get isDark() {
    return current === 'dark';
  },
  set(mode: ThemeMode) {
    current = mode;
    applyTheme(mode);
  },
  toggle() {
    const next: ThemeMode = current === 'dark' ? 'light' : 'dark';
    current = next;
    applyTheme(next);
  },
};
