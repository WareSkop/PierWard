<script lang="ts">
  import PierWardLogo from './PierWardLogo.svelte';

  interface Props {
    agentId: string;
    containerId: string;
    stackName: string;
    containerName: string;
  }

  let { agentId, containerId, stackName, containerName }: Props = $props();

  let shell = $state<'auto' | 'bash' | 'sh'>('auto');
  let status = $state<'connecting' | 'connected' | 'closed' | 'error'>('connecting');
  let errorMsg = $state('');
  let outputText = $state('');
  let termEl = $state<HTMLDivElement | null>(null);

  let socket: WebSocket | null = null;
  let termRows = 28;
  let termCols = 100;

  $effect(() => {
    document.title = `${stackName || 'Stack'} — ${containerName || containerId} (Console)`;
  });

  function computeSize() {
    if (!termEl) return { rows: 28, cols: 100 };
    const rect = termEl.getBoundingClientRect();
    const cols = Math.max(40, Math.floor((rect.width - 24) / 7.8));
    const rows = Math.max(12, Math.floor((rect.height - 24) / 18));
    return { rows, cols };
  }

  function appendTerminalOutput(chunk: string) {
    // Strip OSC sequences (\x1b]...(\x07|\x1b\\)) and CSI/other ANSI sequences (\x1b[...letter or \x1b[@-Z\\-_])
    const cleaned = chunk
      .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, '')
      .replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, '')
      .replace(/\x1b[@-Z\\-_]/g, '');

    let text = outputText;
    for (let i = 0; i < cleaned.length; i++) {
      const ch = cleaned[i];
      if (ch === '\r') {
        if (cleaned[i + 1] === '\n') {
          text += '\n';
          i++;
        } else {
          const lastNl = text.lastIndexOf('\n');
          text = lastNl === -1 ? '' : text.slice(0, lastNl + 1);
        }
      } else if (ch === '\b') {
        if (text.length > 0 && text[text.length - 1] !== '\n') {
          text = text.slice(0, -1);
        }
      } else if (ch === '\x07') {
        // ignore bell
      } else {
        text += ch;
      }
    }
    if (text.length > 200000) {
      text = text.slice(text.length - 160000);
    }
    outputText = text;
    queueMicrotask(() => {
      if (termEl) {
        termEl.scrollTop = termEl.scrollHeight;
      }
    });
  }

  function connect() {
    socket?.close();
    errorMsg = '';
    status = 'connecting';
    const sz = computeSize();
    termRows = sz.rows;
    termCols = sz.cols;

    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const q = new URLSearchParams({
      shell,
      rows: String(termRows),
      cols: String(termCols),
    });
    const ws = new WebSocket(
      `${proto}//${location.host}/api/v1/ws/exec/${encodeURIComponent(agentId)}/${encodeURIComponent(containerId)}?${q.toString()}`,
    );

    ws.onopen = () => {
      status = 'connected';
      termEl?.focus();
    };

    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === 'output' && typeof msg.data === 'string') {
          appendTerminalOutput(msg.data);
        } else if (msg.type === 'error') {
          status = 'error';
          errorMsg = msg.error || 'Unknown error';
        } else if (msg.type === 'closed') {
          status = 'closed';
          appendTerminalOutput('\n[Session closed]\n');
        }
      } catch {
        // ignore malformed frames
      }
    };

    ws.onerror = () => {
      if (status !== 'closed') {
        status = 'error';
        errorMsg = 'WebSocket connection error';
      }
    };

    ws.onclose = () => {
      if (status === 'connected' || status === 'connecting') {
        status = 'closed';
      }
    };

    socket = ws;
  }

  function sendInput(data: string) {
    if (!socket || socket.readyState !== WebSocket.OPEN || !data) return;
    socket.send(JSON.stringify({ type: 'input', data }));
  }

  function handleKeyDown(e: KeyboardEvent) {
    if (e.metaKey) return;
    if (e.ctrlKey && !e.altKey) {
      const k = e.key.toLowerCase();
      if (k === 'v' || k === 'c' && window.getSelection()?.toString()) {
        return;
      }
      if (k.length === 1 && k >= 'a' && k <= 'z') {
        e.preventDefault();
        const code = k.charCodeAt(0) - 96;
        sendInput(String.fromCharCode(code));
        return;
      }
    }

    let seq = '';
    switch (e.key) {
      case 'Enter':
        seq = '\r';
        break;
      case 'Backspace':
        seq = '\x7f';
        break;
      case 'Tab':
        seq = '\t';
        break;
      case 'Escape':
        seq = '\x1b';
        break;
      case 'ArrowUp':
        seq = '\x1b[A';
        break;
      case 'ArrowDown':
        seq = '\x1b[B';
        break;
      case 'ArrowRight':
        seq = '\x1b[C';
        break;
      case 'ArrowLeft':
        seq = '\x1b[D';
        break;
      case 'Home':
        seq = '\x1b[H';
        break;
      case 'End':
        seq = '\x1b[F';
        break;
      case 'Delete':
        seq = '\x1b[3~';
        break;
      default:
        if (e.key.length === 1 && !e.ctrlKey && !e.altKey) {
          seq = e.key;
        }
        break;
    }

    if (seq) {
      e.preventDefault();
      sendInput(seq);
    }
  }

  function handlePaste(e: ClipboardEvent) {
    const txt = e.clipboardData?.getData('text');
    if (txt) {
      e.preventDefault();
      sendInput(txt);
    }
  }

  function handleResize() {
    const sz = computeSize();
    if (sz.rows !== termRows || sz.cols !== termCols) {
      termRows = sz.rows;
      termCols = sz.cols;
      if (socket && socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: 'resize', rows: termRows, cols: termCols }));
      }
    }
  }

  $effect(() => {
    connect();
    window.addEventListener('resize', handleResize);
    return () => {
      window.removeEventListener('resize', handleResize);
      socket?.close();
    };
  });
</script>

<div class="h-screen w-screen flex flex-col bg-[#0B1120] text-[#F8FAFC]">
  <header class="flex flex-wrap items-center justify-between gap-3 border-b border-[#1E293B] bg-[#0F172A] px-4 py-2.5">
    <div class="flex items-center gap-3">
      <PierWardLogo variant="icon" size={24} />
      <span class="rounded-md bg-[#38BDF8]/15 border border-[#38BDF8]/30 px-2.5 py-1 text-xs font-semibold text-[#38BDF8]">
        Stack: {stackName || 'Unknown'}
      </span>
      <div class="text-xs text-slate-300">
        Container: <span class="font-semibold text-white">{containerName || containerId}</span>
      </div>
      {#if status === 'connected'}
        <span class="rounded-full bg-emerald-500/15 border border-emerald-500/30 px-2 py-0.5 text-[11px] text-emerald-300">Connected</span>
      {:else if status === 'connecting'}
        <span class="rounded-full bg-amber-500/15 border border-amber-500/30 px-2 py-0.5 text-[11px] text-amber-300">Connecting...</span>
      {:else if status === 'error'}
        <span class="rounded-full bg-rose-500/15 border border-rose-500/30 px-2 py-0.5 text-[11px] text-rose-300">Error</span>
      {:else}
        <span class="rounded-full bg-slate-800 border border-slate-700 px-2 py-0.5 text-[11px] text-slate-400">Disconnected</span>
      {/if}
    </div>

    <div class="flex items-center gap-2 text-xs">
      <select
        bind:value={shell}
        onchange={() => connect()}
        class="rounded-lg border border-slate-700 bg-slate-800 px-2.5 py-1 text-slate-200"
      >
        <option value="auto">Auto (bash/sh)</option>
        <option value="bash">/bin/bash</option>
        <option value="sh">/bin/sh</option>
      </select>
      <button
        onclick={() => { outputText = ''; termEl?.focus(); }}
        class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-2.5 py-1 text-slate-200"
      >
        Clear
      </button>
      <button
        onclick={() => connect()}
        class="rounded-lg bg-sky-500 hover:bg-sky-400 px-2.5 py-1 font-semibold text-slate-950"
      >
        Reconnect
      </button>
    </div>
  </header>

  {#if errorMsg}
    <div class="border-b border-rose-500/40 bg-rose-500/10 px-4 py-2 text-xs text-rose-300">
      {errorMsg}
    </div>
  {/if}

  <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
  <div
    bind:this={termEl}
    tabindex="0"
    role="textbox"
    aria-label="Container Terminal"
    onkeydown={handleKeyDown}
    onpaste={handlePaste}
    onclick={() => termEl?.focus()}
    class="terminal-surface flex-1 overflow-y-auto bg-black p-3 font-mono text-[13px] leading-[18px] text-emerald-100 whitespace-pre-wrap break-all focus:outline-none cursor-text select-text"
  >{outputText || (status === 'connecting' ? 'Connecting to container shell...\n' : '')}<span class="inline-block w-2 h-4 align-middle bg-emerald-400/80 animate-pulse"></span></div>
</div>
