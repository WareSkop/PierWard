/**
 * Copies text to the clipboard using the Clipboard API in secure contexts,
 * falling back to a temporary textarea + document.execCommand('copy') so
 * copying also works on plain HTTP origins (e.g. LAN IPs or local hostnames).
 */
export async function copyToClipboard(text: string): Promise<void> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch {
      // Fall through to execCommand fallback
    }
  }

  if (typeof document === 'undefined') {
    throw new Error('Failed to write to clipboard');
  }

  const textarea = document.createElement('textarea');
  textarea.value = text;
  textarea.setAttribute('readonly', '');
  textarea.style.position = 'fixed';
  textarea.style.top = '0';
  textarea.style.left = '0';
  textarea.style.width = '1px';
  textarea.style.height = '1px';
  textarea.style.padding = '0';
  textarea.style.border = 'none';
  textarea.style.outline = 'none';
  textarea.style.boxShadow = 'none';
  textarea.style.background = 'transparent';
  textarea.style.opacity = '0';
  textarea.style.pointerEvents = 'none';

  const previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  const container = (previousFocus && previousFocus.closest('dialog')) || document.body;

  container.appendChild(textarea);
  try {
    textarea.focus({ preventScroll: true });
    textarea.select();
    textarea.setSelectionRange(0, textarea.value.length);
    const copied = document.execCommand('copy');
    if (!copied) {
      throw new Error('Failed to write to clipboard');
    }
  } finally {
    container.removeChild(textarea);
    previousFocus?.focus({ preventScroll: true });
  }
}
