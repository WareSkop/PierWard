<script lang="ts">
  import {
    api,
    type Agent,
    type BackupHookBinding,
    type BackupPolicy,
    type BackupRun,
    type BackupSnapshot,
    type BackupTarget,
    type NotificationChannel,
    type ScriptParamDef,
    type ScriptTemplate,
    type Stack,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';
  import Icon from './Icon.svelte';

  interface Props {
    agents: Agent[];
  }

  let { agents }: Props = $props();

  let tab = $state<'policies' | 'snapshots' | 'targets' | 'scripts'>('policies');
  let showTargetModal = $state(false);
  let showPolicyModal = $state(false);
  let showScriptModal = $state(false);

  let targets = $state<BackupTarget[]>([]);
  let policies = $state<BackupPolicy[]>([]);
  let scripts = $state<ScriptTemplate[]>([]);
  let runs = $state<BackupRun[]>([]);
  let stacks = $state<Stack[]>([]);
  let channels = $state<NotificationChannel[]>([]);
  let snapshots = $state<BackupSnapshot[]>([]);

  let error = $state('');
  let notice = $state('');

  // New target form
  let tName = $state('');
  let tType = $state<'hub' | 'rest' | 'sftp' | 'smb' | 'nfs' | 'local'>('hub');
  let tURI = $state('./data/backups');
  let tMountRoot = $state('');
  let tMarker = $state('.pierward-backup-target');
  let tRequireMount = $state(false);
  let tResticPass = $state('');
  let tRestUser = $state('');
  let tRestPass = $state('');
  let tSftpKey = $state('');

  // Policy form (Create / Edit)
  let editingPolicyId = $state('');
  let pStackId = $state('');
  let pTargetId = $state('');
  let pCron = $state('0 3 * * *');
  let pKeepDaily = $state(7);
  let pKeepWeekly = $state(4);
  let pKeepMonthly = $state(6);
  let pPrune = $state(true);
  let pEnabled = $state(true);
  let pHooks = $state<BackupHookBinding[]>([]);
  let savingPolicy = $state(false);
  let deletingPolicyId = $state('');
  let policyFormEl = $state<HTMLDivElement | null>(null);

  // Script Template form (Create / Edit)
  let editingScriptId = $state('');
  let sName = $state('');
  let sDesc = $state('');
  let sCategory = $state('custom');
  let sTarget = $state<'host' | 'container'>('container');
  let sShell = $state('/bin/sh');
  let sTimeout = $state(300);
  let sScript = $state('');
  let sParams = $state<ScriptParamDef[]>([]);
  let savingScript = $state(false);
  let deletingScriptId = $state('');
  let seedingScripts = $state(false);
  let showVarHelp = $state(false);

  // Snapshot browser & restore
  let snapTargetId = $state('');
  let snapStackId = $state('');
  let restoreMode = $state<'folder' | 'container'>('folder');
  let restoreSnapshotId = $state('');
  let restoreAgentId = $state('');
  let restoreStackId = $state('');
  let restoreTargetPath = $state('/tmp/pierward-restore');
  let runRestoreHooks = $state(true);
  let restoring = $state(false);
  let restorePercent = $state(0);
  let restoreStage = $state('');
  let restoreLogs = $state<{ ts: string; stage: string; message: string; percent: number }[]>([]);
  let restoreSocket: WebSocket | null = null;

  // Notification channel form
  let cName = $state('');
  let cType = $state<'webhook' | 'ntfy' | 'discord'>('webhook');
  let cEndpoint = $state('');
  let cSecret = $state('');

  function onTargetTypeChange() {
    if (tType === 'hub' && !tURI.trim()) {
      tURI = './data/backups';
    } else if (tType !== 'hub' && tURI.trim() === './data/backups') {
      tURI = '';
    }
  }

  function resetPolicyForm() {
    editingPolicyId = '';
    if (stacks.length > 0 && !stacks.some((s) => s.id === pStackId)) {
      pStackId = stacks[0].id;
    }
    if (targets.length > 0 && !targets.some((t) => t.id === pTargetId)) {
      pTargetId = targets[0].id;
    }
    pCron = '0 3 * * *';
    pKeepDaily = 7;
    pKeepWeekly = 4;
    pKeepMonthly = 6;
    pPrune = true;
    pEnabled = true;
    pHooks = [];
  }

  function editPolicy(pol: BackupPolicy) {
    editingPolicyId = pol.id;
    pStackId = pol.stack_id;
    pTargetId = pol.target_id;
    pCron = pol.schedule_cron || '0 3 * * *';
    pKeepDaily = pol.keep_daily;
    pKeepWeekly = pol.keep_weekly;
    pKeepMonthly = pol.keep_monthly;
    pPrune = pol.prune;
    pEnabled = pol.enabled;
    pHooks = (pol.hooks ?? []).map((h) => ({
      ...h,
      params: { ...(h.params ?? {}) },
    }));
    showPolicyModal = true;
  }

  function extractComposeServices(composeYaml: string): string[] {
    const lines = (composeYaml || '').split('\n');
    const services: string[] = [];
    let inServices = false;
    let serviceIndent = -1;
    for (const raw of lines) {
      if (!raw.trim() || raw.trim().startsWith('#')) continue;
      const indent = raw.search(/\S/);
      const trimmed = raw.trim();
      if (!inServices) {
        if (indent === 0 && trimmed === 'services:') {
          inServices = true;
        }
        continue;
      }
      if (indent === 0) break;
      if (serviceIndent === -1) serviceIndent = indent;
      if (indent === serviceIndent && trimmed.endsWith(':')) {
        const name = trimmed.slice(0, -1).trim();
        if (name && !services.includes(name)) services.push(name);
      }
    }
    return services;
  }

  function addPolicyHook() {
    const firstTmpl = scripts[0];
    const defaultParams: Record<string, string> = {};
    for (const p of firstTmpl?.params ?? []) {
      if (p.name && p.default_value) defaultParams[p.name] = p.default_value;
    }
    const stackSvcs = extractComposeServices(stacks.find((s) => s.id === pStackId)?.compose_yaml || '');
    pHooks = [
      ...pHooks,
      {
        id: crypto.randomUUID ? crypto.randomUUID() : `hook-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
        template_id: firstTmpl?.id || '',
        phase: 'pre_backup',
        service: stackSvcs[0] || '',
        params: defaultParams,
        run_on_error: false,
        enabled: true,
      },
    ];
  }

  function onHookTemplateChange(idx: number, templateId: string) {
    const tmpl = scripts.find((s) => s.id === templateId);
    const nextParams: Record<string, string> = {};
    for (const p of tmpl?.params ?? []) {
      if (p.name) nextParams[p.name] = p.default_value ?? '';
    }
    pHooks = pHooks.map((h, i) => (i === idx ? { ...h, template_id: templateId, params: nextParams } : h));
  }

  function removePolicyHook(idx: number) {
    pHooks = pHooks.filter((_, i) => i !== idx);
  }

  function movePolicyHook(idx: number, dir: -1 | 1) {
    const targetIdx = idx + dir;
    if (targetIdx < 0 || targetIdx >= pHooks.length) return;
    const copy = [...pHooks];
    const [item] = copy.splice(idx, 1);
    copy.splice(targetIdx, 0, item);
    pHooks = copy;
  }

  function resetScriptForm() {
    editingScriptId = '';
    sName = '';
    sDesc = '';
    sCategory = 'custom';
    sTarget = 'container';
    sShell = '/bin/sh';
    sTimeout = 300;
    sScript = '#!/bin/sh\nset -eu\necho "Running on $PIERWARD_SERVICE_NAME ($PIERWARD_CONTAINER_NAME)"\n';
    sParams = [{ name: 'DUMP_DIR', default_value: '/backup', description: 'Target directory' }];
  }

  function editScriptTemplate(sc: ScriptTemplate) {
    editingScriptId = sc.id;
    sName = sc.name;
    sDesc = sc.description;
    sCategory = sc.category || 'custom';
    sTarget = sc.target;
    sShell = sc.shell || '/bin/sh';
    sTimeout = sc.timeout_sec || 300;
    sScript = sc.script;
    sParams = (sc.params ?? []).map((p) => ({ ...p }));
    showScriptModal = true;
  }

  async function saveScriptTemplate() {
    if (!sName.trim() || !sScript.trim()) {
      error = 'Script name and body are required.';
      return;
    }
    savingScript = true;
    error = '';
    notice = '';
    try {
      const payload = {
        name: sName.trim(),
        description: sDesc.trim(),
        category: sCategory.trim() || 'custom',
        target: sTarget,
        shell: sShell.trim() || '/bin/sh',
        timeout_sec: Number(sTimeout) || 300,
        script: sScript,
        params: sParams.filter((p) => p.name.trim() !== '').map((p) => ({
          name: p.name.trim(),
          default_value: p.default_value ?? '',
          description: p.description ?? '',
        })),
      };
      if (editingScriptId) {
        await api.updateScriptTemplate(editingScriptId, payload);
        notice = 'Script template updated.';
      } else {
        await api.createScriptTemplate(payload);
        notice = 'Script template created.';
      }
      showScriptModal = false;
      resetScriptForm();
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save script template';
    } finally {
      savingScript = false;
    }
  }

  async function deleteScriptTemplate(sc: ScriptTemplate) {
    if (!confirm(`Delete script template "${sc.name}"?`)) return;
    deletingScriptId = sc.id;
    error = '';
    notice = '';
    try {
      await api.deleteScriptTemplate(sc.id);
      notice = `Script template "${sc.name}" deleted.`;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to delete script template';
    } finally {
      deletingScriptId = '';
    }
  }

  async function restoreExampleScripts() {
    seedingScripts = true;
    error = '';
    notice = '';
    try {
      const res = await api.seedScriptTemplates();
      scripts = res.scripts ?? [];
      notice = res.inserted > 0 ? `Restored ${res.inserted} example script template(s).` : 'All example script templates are already present.';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to restore example scripts';
    } finally {
      seedingScripts = false;
    }
  }

  function matchingRestorePolicy(stackId: string, targetId: string): BackupPolicy | undefined {
    return (
      policies.find((p) => p.stack_id === stackId && p.target_id === targetId && (p.hooks?.length ?? 0) > 0) ||
      policies.find((p) => p.stack_id === stackId && (p.hooks?.length ?? 0) > 0)
    );
  }

  function targetLabel(targetId: string, fallback = ''): string {
    return fallback || targets.find((t) => t.id === targetId)?.name || targetId;
  }

  function targetTypeFor(targetId: string): string {
    return targets.find((t) => t.id === targetId)?.type || '';
  }

  function stackLabel(stackId: string, fallback = ''): string {
    return fallback || stacks.find((s) => s.id === stackId)?.name || stackId;
  }

  async function loadAll() {
    error = '';
    try {
      const [tRes, pRes, rRes, sRes, cRes, scRes] = await Promise.all([
        api.listBackupTargets(),
        api.listBackupPolicies(),
        api.listBackupRuns(),
        api.listStacks(),
        api.listNotificationChannels(),
        api.listScriptTemplates(),
      ]);
      targets = tRes.targets ?? [];
      policies = pRes.policies ?? [];
      runs = rRes.runs ?? [];
      stacks = sRes.stacks ?? [];
      channels = cRes.channels ?? [];
      scripts = scRes.scripts ?? [];
      if (!pStackId && stacks.length > 0) pStackId = stacks[0].id;
      if (!pTargetId && targets.length > 0) pTargetId = targets[0].id;
      if (!snapTargetId && targets.length > 0) snapTargetId = targets[0].id;
      if (!restoreAgentId && agents.length > 0) restoreAgentId = agents[0].id;
      if (!restoreStackId && stacks.length > 0) restoreStackId = stacks[0].id;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load backup data';
    }
  }

  async function createTarget() {
    error = '';
    notice = '';
    try {
      await api.createBackupTarget({
        name: tName.trim(),
        type: tType,
        uri: tURI.trim(),
        mount_root: tType === 'hub' ? undefined : tMountRoot.trim() || undefined,
        marker_file: tType === 'hub' ? undefined : tMarker.trim() || undefined,
        require_mountpoint: tType === 'hub' ? false : tRequireMount || tType === 'smb' || tType === 'nfs',
        restic_password: tType === 'hub' ? undefined : tResticPass,
        rest_username: tRestUser.trim() || undefined,
        rest_password: tRestPass || undefined,
        sftp_key: tSftpKey.trim() || undefined,
      });
      tName = '';
      tURI = tType === 'hub' ? './data/backups' : '';
      tResticPass = '';
      tRestPass = '';
      tSftpKey = '';
      notice = 'Backup target created.';
      showTargetModal = false;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to create backup target';
    }
  }

  async function testTarget(id: string) {
    error = '';
    notice = '';
    try {
      const res = await api.testBackupTarget(id);
      notice = `Target OK (${res.result.restic_version || 'hub-archive'}) — ${res.result.message || 'ready'}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Target test failed';
    }
  }

  async function runMaintenance(tgt: BackupTarget, action: 'check' | 'unlock') {
    const agentId = restoreAgentId || agents[0]?.id;
    if (tgt.type !== 'hub' && !agentId) {
      error = 'No agent selected.';
      return;
    }
    if (action === 'unlock' && !confirm('Really remove stale locks from the Restic repository?')) return;
    error = '';
    notice = '';
    try {
      const res = await api.backupMaintenance({
        agent_id: tgt.type === 'hub' ? undefined : agentId,
        target_id: tgt.id,
        action,
        read_data_subset: tgt.type !== 'hub' && action === 'check' ? '5%' : undefined,
      });
      notice = `Maintenance (${res.result.action}) completed: ${res.result.output || 'OK'}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Maintenance failed';
    }
  }

  async function savePolicy() {
    if (!pStackId || !pTargetId) {
      error = 'Stack and Backup Target are required.';
      return;
    }
    savingPolicy = true;
    error = '';
    notice = '';
    try {
      const payload = {
        stack_id: pStackId,
        target_id: pTargetId,
        schedule_cron: pCron.trim(),
        keep_daily: Number(pKeepDaily),
        keep_weekly: Number(pKeepWeekly),
        keep_monthly: Number(pKeepMonthly),
        prune: pPrune,
        enabled: pEnabled,
        hooks: pHooks.filter((h) => h.template_id),
      };
      if (editingPolicyId) {
        await api.updateBackupPolicy(editingPolicyId, payload);
        notice = 'Backup policy updated.';
      } else {
        await api.createBackupPolicy(payload);
        notice = 'Backup policy created.';
      }
      resetPolicyForm();
      showPolicyModal = false;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to save policy';
    } finally {
      savingPolicy = false;
    }
  }

  async function deletePolicy(pol: BackupPolicy) {
    deletingPolicyId = pol.id;
    error = '';
    notice = '';
    try {
      await api.deleteBackupPolicy(pol.id);
      if (editingPolicyId === pol.id) {
        resetPolicyForm();
      }
      notice = `Backup policy for "${stackLabel(pol.stack_id, pol.stack_name)}" deleted.`;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to delete policy';
    } finally {
      deletingPolicyId = '';
    }
  }

  async function runNow(policyId: string) {
    error = '';
    notice = '';
    try {
      const res = await api.runBackupNow({ policy_id: policyId });
      notice = `Backup succeeded (Snapshot ${res.run.snapshot_id || '-'})`;
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Backup failed';
      await loadAll();
    }
  }

  async function loadSnapshots() {
    if (!snapTargetId) return;
    error = '';
    try {
      const res = await api.listBackupSnapshots(snapTargetId, snapStackId);
      snapshots = res.snapshots ?? [];
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load snapshots';
    }
  }

  function selectSnapshotForRestore(sn: BackupSnapshot) {
    restoreSnapshotId = sn.short_id || sn.id;
    const stackTag = (sn.tags ?? []).find((t) => t.startsWith('stack:'));
    if (stackTag) {
      const name = stackTag.slice('stack:'.length);
      const matched = stacks.find((s) => s.name.toLowerCase() === name.toLowerCase());
      if (matched) {
        restoreStackId = matched.id;
        restoreAgentId = matched.agent_id;
      }
    }
  }

  function executeRestore() {
    if (restoring) return;
    const snapId = restoreSnapshotId.trim();
    if (!snapTargetId || !snapId) {
      error = 'Backup Target and Snapshot ID are required.';
      return;
    }
    if (restoreMode === 'folder') {
      if (!restoreAgentId || !restoreTargetPath.trim()) {
        error = 'Target Agent and Target Path are required for folder restore.';
        return;
      }
    } else {
      const st = stacks.find((s) => s.id === restoreStackId);
      if (!st) {
        error = 'Target Stack is required for container restore.';
        return;
      }
      const msg =
        `Restore snapshot "${snapId}" directly to stack "${st.name}"?\n\n` +
        `This will STOP all running containers in "${st.name}", DELETE all existing files in the stack directory and its volumes, ` +
        `restore the snapshot contents, and restart the containers.`;
      if (!confirm(msg)) return;
    }

    restoreSocket?.close();
    restoring = true;
    restorePercent = 0;
    restoreStage = 'connecting';
    restoreLogs = [];
    error = '';
    notice = '';

    const selectedStack = stacks.find((s) => s.id === restoreStackId);
    const matchedPol = restoreMode === 'container' ? matchingRestorePolicy(restoreStackId, snapTargetId) : undefined;
    const wsURL = api.backupRestoreWsURL({
      agent_id: restoreMode === 'container' ? selectedStack?.agent_id : restoreAgentId,
      target_id: snapTargetId,
      snapshot_id: snapId,
      mode: restoreMode,
      target_path: restoreMode === 'folder' ? restoreTargetPath.trim() : undefined,
      stack_id: restoreMode === 'container' ? restoreStackId : undefined,
      stack_name: restoreMode === 'container' ? selectedStack?.name : undefined,
      policy_id: matchedPol?.id,
      skip_hooks: restoreMode === 'container' ? !runRestoreHooks : true,
    });

    const ws = new WebSocket(wsURL);
    restoreSocket = ws;

    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === 'progress') {
          restoreStage = msg.stage || 'restoring';
          if (typeof msg.percent === 'number') {
            restorePercent = Math.max(0, Math.min(100, msg.percent));
          }
          restoreLogs = [
            ...restoreLogs,
            {
              ts: msg.ts || new Date().toISOString().slice(11, 19),
              stage: msg.stage || '',
              message: msg.message || '',
              percent: msg.percent ?? 0,
            },
          ];
        } else if (msg.type === 'done') {
          restoring = false;
          if (msg.ok) {
            restorePercent = 100;
            restoreStage = 'completed';
            const r = msg.result ?? {};
            if (restoreMode === 'container') {
              const volCount = (r.restored_volumes ?? []).length;
              const pathCount = (r.restored_paths ?? []).length;
              const ctrCount = (r.restarted_containers ?? []).length;
              notice = `Snapshot ${r.snapshot_id || snapId} restored to stack (${pathCount} path(s), ${volCount} volume(s), ${ctrCount} container(s) restarted).`;
              if (Array.isArray(r.warnings) && r.warnings.length > 0) {
                notice += ` Warnings: ${r.warnings.join('; ')}`;
              }
            } else {
              notice = `Snapshot ${r.snapshot_id || snapId} restored to ${r.target_path || restoreTargetPath.trim()}.`;
            }
          } else {
            restoreStage = 'failed';
            error = msg.error || 'Restore failed';
          }
          ws.close();
          if (restoreSocket === ws) restoreSocket = null;
        }
      } catch {
        // ignore malformed frame
      }
    };

    ws.onerror = () => {
      if (restoring) {
        restoring = false;
        restoreStage = 'failed';
        error = 'Restore WebSocket connection error';
      }
    };

    ws.onclose = () => {
      if (restoring) {
        restoring = false;
      }
      if (restoreSocket === ws) {
        restoreSocket = null;
      }
    };
  }

  async function createChannel() {
    error = '';
    notice = '';
    try {
      await api.createNotificationChannel({
        name: cName.trim(),
        type: cType,
        endpoint: cEndpoint.trim(),
        secret: cSecret || undefined,
      });
      cName = '';
      cEndpoint = '';
      cSecret = '';
      notice = 'Alert channel created.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to create alert channel';
    }
  }

  async function testChannel(id: string) {
    error = '';
    notice = '';
    try {
      await api.testNotificationChannel(id);
      notice = 'Test notification sent.';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Test notification failed';
    }
  }

  $effect(() => {
    loadAll();
    return () => {
      restoreSocket?.close();
    };
  });

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (notice) toast.success(notice);
  });
</script>

<div class="space-y-5">
  <!-- Sub-Tabs Header -->
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="flex flex-wrap gap-1 rounded-xl border border-slate-800 bg-slate-900 p-1 text-xs">
      <button
        type="button"
        onclick={() => (tab = 'policies')}
        class="rounded-lg px-3 py-1.5 font-medium transition {tab === 'policies'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        Policies &amp; Runs ({policies.length})
      </button>
      <button
        type="button"
        onclick={() => (tab = 'snapshots')}
        class="rounded-lg px-3 py-1.5 font-medium transition {tab === 'snapshots'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        Snapshots &amp; Restore
      </button>
      <button
        type="button"
        onclick={() => (tab = 'targets')}
        class="rounded-lg px-3 py-1.5 font-medium transition {tab === 'targets'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        Backup Targets ({targets.length})
      </button>
      <button
        type="button"
        onclick={() => (tab = 'scripts')}
        class="rounded-lg px-3 py-1.5 font-medium transition {tab === 'scripts'
          ? 'bg-sky-500/20 text-sky-300 border border-sky-500/40'
          : 'text-slate-400 hover:text-white'}"
      >
        Scripts ({scripts.length})
      </button>
    </div>

    <div class="flex gap-2 text-xs">
      {#if tab === 'policies'}
        <button
          type="button"
          onclick={() => {
            resetPolicyForm();
            showPolicyModal = true;
          }}
          class="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 font-semibold text-slate-950"
        >
          <Icon name="plus" size={14} />
          <span>New Policy</span>
        </button>
      {:else if tab === 'targets'}
        <button
          type="button"
          onclick={() => (showTargetModal = true)}
          class="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 font-semibold text-slate-950"
        >
          <Icon name="plus" size={14} />
          <span>New Target</span>
        </button>
      {:else if tab === 'scripts'}
        <button
          type="button"
          onclick={restoreExampleScripts}
          disabled={seedingScripts}
          class="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 disabled:opacity-50 px-3 py-2 text-slate-200"
        >
          <span>{seedingScripts ? 'Restoring...' : 'Restore Examples'}</span>
        </button>
        <button
          type="button"
          onclick={() => {
            resetScriptForm();
            showScriptModal = true;
          }}
          class="inline-flex items-center gap-1.5 rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 font-semibold text-slate-950"
        >
          <Icon name="plus" size={14} />
          <span>New Script Template</span>
        </button>
      {/if}
    </div>
  </div>

  {#if error}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-300">{error}</div>
  {/if}
  {#if notice}
    <div class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-300">{notice}</div>
  {/if}

  {#if tab === 'targets'}
  <!-- 1. Backup Targets -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">Backup Targets</h2>
      <p class="text-xs text-slate-400">
        Choose <code>Hub</code> for zero-config stack + volume backups streamed directly to the Hub (<code>.tar.zst</code> over WebSocket, direct or via Proxy), or configure Restic targets (<code>rest</code>, <code>sftp</code>, <code>smb</code>, <code>nfs</code>, <code>local</code>).
      </p>
    </div>

    {#if targets.length === 0}
      <div class="rounded-xl border border-dashed border-slate-800 p-8 text-center text-xs text-slate-400">
        No backup targets configured yet. Click "+ New Target" to add one.
      </div>
    {:else}
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        {#each targets as tgt}
          <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-2 text-xs">
            <div class="flex items-center justify-between">
              <div class="flex items-center gap-2">
                <strong class="text-white">{tgt.name}</strong>
                <span class="rounded border px-1.5 py-0.5 text-[10px] uppercase {tgt.type === 'hub' ? 'border-sky-500/40 bg-sky-500/10 text-sky-300' : 'border-slate-700 text-slate-300'}">
                  {tgt.type}
                </span>
              </div>
              <button onclick={() => api.deleteBackupTarget(tgt.id).then(loadAll)} class="text-rose-400 hover:text-rose-300">Delete</button>
            </div>
            <div class="font-mono text-[11px] text-slate-400 break-all">{tgt.uri}</div>
            <div class="flex flex-wrap gap-1.5 pt-1">
              <button onclick={() => testTarget(tgt.id)} class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200">Test</button>
              <button onclick={() => runMaintenance(tgt, 'check')} class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200">
                {tgt.type === 'hub' ? 'Verify Checksums' : 'Check (5%)'}
              </button>
              {#if tgt.type !== 'hub'}
                <button onclick={() => runMaintenance(tgt, 'unlock')} class="rounded border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 px-2.5 py-1 text-amber-200">Unlock</button>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
  {:else if tab === 'policies'}
  <!-- 2. Backup Policies & Runs -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">Configured Backup Policies ({policies.length})</h2>
      <p class="text-xs text-slate-400">
        Assign stacks to backup targets with a schedule and GFS retention.
      </p>
    </div>

    <div class="space-y-2">
      {#if policies.length === 0}
        <p class="text-xs text-slate-400">No backup policies configured yet. Click "+ New Policy" to create one.</p>
      {:else}
        <div class="space-y-1.5">
          {#each policies as pol (pol.id)}
            {@const tTypeBadge = targetTypeFor(pol.target_id)}
            <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="text-white">{stackLabel(pol.stack_id, pol.stack_name)}</strong>
                <span class="text-slate-500">→</span>
                <span class="text-sky-300">{targetLabel(pol.target_id, pol.target_name)}</span>
                {#if tTypeBadge}
                  <span class="rounded border border-slate-700 px-1.5 py-0.5 text-[10px] uppercase text-slate-300">{tTypeBadge}</span>
                {/if}
                <span
                  class="rounded px-1.5 py-0.5 text-[11px] font-semibold {pol.enabled
                    ? 'bg-emerald-500/15 text-emerald-300'
                    : 'bg-slate-800 text-slate-400'}"
                >
                  {pol.enabled ? 'enabled' : 'paused'}
                </span>
                <span class="font-mono text-sky-300">{pol.schedule_cron || 'manual'}</span>
                <span class="text-slate-400">GFS: {pol.keep_daily}d / {pol.keep_weekly}w / {pol.keep_monthly}m</span>
                {#if pol.prune}
                  <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[11px] text-slate-300">Prune</span>
                {/if}
                {#if (pol.hooks?.length ?? 0) > 0}
                  <span class="rounded border border-violet-500/30 bg-violet-500/10 px-1.5 py-0.5 text-[11px] text-violet-300">
                    {pol.hooks?.length} hook{pol.hooks?.length === 1 ? '' : 's'}
                  </span>
                {/if}
              </div>
              <div class="flex flex-wrap gap-1.5">
                <button
                  onclick={() => runNow(pol.id)}
                  class="rounded bg-emerald-500 hover:bg-emerald-400 px-2.5 py-1 font-semibold text-slate-950"
                >
                  Backup Now
                </button>
                <button
                  onclick={() => editPolicy(pol)}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200"
                >
                  Edit
                </button>
                <button
                  onclick={() => deletePolicy(pol)}
                  disabled={deletingPolicyId === pol.id}
                  class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-50 px-2.5 py-1 text-rose-300"
                >
                  {deletingPolicyId === pol.id ? 'Deleting...' : 'Delete'}
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>

    <h3 class="text-xs font-semibold text-slate-300 pt-2 border-t border-slate-800/80">Recent Backup Runs</h3>
    <div class="space-y-1.5 max-h-72 overflow-y-auto">
      {#each runs as run}
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
          <div>
            <span class="font-semibold text-white">{run.stack_name}</span>
            <span class="ml-2 text-slate-400">({run.trigger})</span>
            {#if run.snapshot_id}<span class="ml-2 font-mono text-sky-400">{run.snapshot_id}</span>{/if}
            {#if run.error_message}<div class="text-rose-300">{run.error_message}</div>{/if}
          </div>
          <div class="text-slate-400">
            <span class="rounded px-2 py-0.5 {run.status === 'success' ? 'bg-emerald-500/15 text-emerald-300' : run.status === 'failed' ? 'bg-rose-500/15 text-rose-300' : 'bg-amber-500/15 text-amber-300'}">{run.status}</span>
            <span class="ml-2">{run.duration_ms} ms</span>
          </div>
        </div>
      {:else}
        <div class="text-xs text-slate-500">No backup runs yet.</div>
      {/each}
    </div>
  </section>
  {:else if tab === 'scripts'}
  <!-- Script Template Library -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-start justify-between gap-2">
      <div>
        <h2 class="text-base font-semibold text-white">Script Template Library ({scripts.length})</h2>
        <p class="text-xs text-slate-400">
          Define reusable pre/post-backup and restore scripts once and assign them to any container or service in a Backup Policy without hardcoding container names.
        </p>
      </div>
    </div>

    {#if scripts.length === 0}
      <div class="rounded-xl border border-dashed border-slate-800 p-8 text-center text-xs text-slate-400">
        No script templates yet. Click "Restore Examples" or "+ New Script Template".
      </div>
    {:else}
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        {#each scripts as sc (sc.id)}
          <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-2 text-xs">
            <div class="flex items-start justify-between gap-2">
              <div class="space-y-1">
                <div class="flex flex-wrap items-center gap-1.5">
                  <strong class="text-white">{sc.name}</strong>
                  <span class="rounded border px-1.5 py-0.5 text-[10px] uppercase {sc.target === 'container'
                    ? 'border-violet-500/40 bg-violet-500/10 text-violet-300'
                    : 'border-sky-500/40 bg-sky-500/10 text-sky-300'}">
                    {sc.target === 'container' ? 'Container' : 'Agent Host'}
                  </span>
                  <span class="rounded border border-slate-700 px-1.5 py-0.5 text-[10px] uppercase text-slate-300">
                    {sc.category}
                  </span>
                  {#if sc.is_builtin}
                    <span class="rounded bg-slate-800 px-1.5 py-0.5 text-[10px] text-slate-400">Built-in</span>
                  {/if}
                </div>
                {#if sc.description}
                  <p class="text-[11px] text-slate-400">{sc.description}</p>
                {/if}
              </div>
              <div class="flex gap-1.5 shrink-0">
                <button
                  type="button"
                  onclick={() => editScriptTemplate(sc)}
                  class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200"
                >
                  Edit
                </button>
                <button
                  type="button"
                  onclick={() => deleteScriptTemplate(sc)}
                  disabled={deletingScriptId === sc.id}
                  class="rounded border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-50 px-2.5 py-1 text-rose-300"
                >
                  {deletingScriptId === sc.id ? '...' : 'Delete'}
                </button>
              </div>
            </div>
            <div class="flex flex-wrap items-center gap-3 text-[11px] text-slate-500 font-mono">
              <span>Shell: {sc.shell}</span>
              <span>Timeout: {sc.timeout_sec}s</span>
              {#if (sc.params?.length ?? 0) > 0}
                <span>Params: {sc.params.map((p) => p.name).join(', ')}</span>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
  {:else}
  <!-- 3. Snapshot Browser & Restore -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">Snapshot Browser &amp; Restore</h2>
      <p class="text-xs text-slate-400">
        Inspect stored snapshots on any Hub or Restic target and restore them either to a staging folder or directly into a stack's containers and volumes.
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2 text-xs">
      <button
        type="button"
        onclick={() => (restoreMode = 'folder')}
        class="rounded-lg border px-3 py-1.5 font-medium transition {restoreMode === 'folder'
          ? 'border-sky-500/60 bg-sky-500/15 text-sky-200'
          : 'border-slate-700 bg-slate-950 text-slate-400 hover:text-slate-200'}"
      >
        Restore to Folder
      </button>
      <button
        type="button"
        onclick={() => (restoreMode = 'container')}
        class="rounded-lg border px-3 py-1.5 font-medium transition {restoreMode === 'container'
          ? 'border-amber-500/60 bg-amber-500/15 text-amber-200'
          : 'border-slate-700 bg-slate-950 text-slate-400 hover:text-slate-200'}"
      >
        Restore to Container / Stack
      </button>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <div class="space-y-1">
        <label for="snap-target" class="block text-[11px] font-medium text-slate-400">
          Backup Target
        </label>
        <select id="snap-target" bind:value={snapTargetId} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          {#each targets as tgt}<option value={tgt.id}>{tgt.name} ({tgt.type})</option>{/each}
        </select>
      </div>

      <div class="space-y-1">
        <label for="snap-stack" class="block text-[11px] font-medium text-slate-400">
          Stack Filter
        </label>
        <select id="snap-stack" bind:value={snapStackId} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
          <option value="">All Stacks</option>
          {#each stacks as st}<option value={st.id}>{st.name}</option>{/each}
        </select>
      </div>

      <div class="flex items-end">
        <button onclick={loadSnapshots} class="w-full rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-2 text-slate-100">
          Load Snapshots
        </button>
      </div>
    </div>

    {#if snapshots.length > 0}
      <div class="space-y-1.5 max-h-56 overflow-y-auto">
        {#each snapshots as sn}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
            <div>
              <span class="font-mono text-sky-400">{sn.short_id || sn.id}</span>
              <span class="ml-2 text-slate-300">{sn.time}</span>
              <span class="ml-2 text-slate-500">{(sn.tags ?? []).join(', ')}</span>
            </div>
            <button onclick={() => selectSnapshotForRestore(sn)} class="rounded border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-sky-200 hover:bg-sky-500/20">Select for Restore</button>
          </div>
        {/each}
      </div>
    {/if}

    {#if restoreMode === 'container'}
      {@const restorePol = matchingRestorePolicy(restoreStackId, snapTargetId)}
      {@const restoreHooks = (restorePol?.hooks ?? []).filter((h) => h.enabled && (h.phase === 'pre_restore' || h.phase === 'post_restore'))}
      <div class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-200 space-y-1.5">
        <div>
          <strong>Container Restore:</strong> Stops all running containers in the selected stack, deletes all existing files in the stack directory and its volumes, restores the snapshot files &amp; volumes, and restarts the containers.
        </div>
        {#if restoreHooks.length > 0}
          <label class="flex items-center gap-2 text-amber-100 pt-1">
            <input type="checkbox" bind:checked={runRestoreHooks} />
            <span>
              Execute {restoreHooks.length} restore hook{restoreHooks.length === 1 ? '' : 's'} from backup policy
              ({restoreHooks.map((h) => `${h.phase}${h.service ? `:${h.service}` : ''}`).join(', ')})
            </span>
          </label>
        {/if}
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-4 gap-3 text-xs">
      {#if restoreMode === 'folder'}
        <div class="space-y-1">
          <label for="restore-agent" class="block text-[11px] font-medium text-slate-400">
            Target Agent
          </label>
          <select id="restore-agent" bind:value={restoreAgentId} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            {#each agents as ag}<option value={ag.id}>{ag.name} ({ag.status})</option>{/each}
          </select>
        </div>
      {:else}
        <div class="space-y-1 md:col-span-2">
          <label for="restore-stack" class="block text-[11px] font-medium text-slate-400">
            Target Stack (Container &amp; Volumes)
          </label>
          <select id="restore-stack" bind:value={restoreStackId} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            {#each stacks as st}
              {@const agName = agents.find((a) => a.id === st.agent_id)?.name || st.agent_id}
              <option value={st.id}>{st.name} (Agent: {agName})</option>
            {/each}
          </select>
        </div>
      {/if}

      <div class="space-y-1">
        <label for="restore-snapshot-id" class="block text-[11px] font-medium text-slate-400">
          Snapshot ID
        </label>
        <input
          id="restore-snapshot-id"
          bind:value={restoreSnapshotId}
          placeholder="Snapshot ID (or latest)"
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
        />
      </div>

      {#if restoreMode === 'folder'}
        <div class="space-y-1">
          <label for="restore-target-path" class="block text-[11px] font-medium text-slate-400">
            Target Path on Agent
          </label>
          <input
            id="restore-target-path"
            bind:value={restoreTargetPath}
            placeholder="/tmp/pierward-restore"
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"
          />
        </div>
      {/if}

      <div class="flex items-end">
        <button
          onclick={executeRestore}
          disabled={restoring}
          class="w-full rounded-lg bg-amber-500 hover:bg-amber-400 disabled:opacity-50 px-3 py-2 font-semibold text-slate-950"
        >
          {restoring ? `Restoring (${restorePercent}%)...` : restoreMode === 'container' ? 'Restore to Container' : 'Restore to Folder'}
        </button>
      </div>
    </div>

    {#if restoring || restoreLogs.length > 0}
      <div class="rounded-xl border border-slate-800 bg-slate-950 p-3 space-y-2 text-xs">
        <div class="flex items-center justify-between gap-2">
          <span class="font-semibold text-slate-200">
            Restore Progress
            {#if restoreStage}
              <span class="ml-2 rounded bg-slate-800 px-1.5 py-0.5 text-[10px] uppercase text-sky-300">{restoreStage}</span>
            {/if}
          </span>
          <span class="font-mono text-sky-300">{restorePercent}%</span>
        </div>
        <div class="h-2 w-full overflow-hidden rounded-full bg-slate-800">
          <div
            class="h-full transition-all duration-200 {restoreStage === 'failed' ? 'bg-rose-500' : restoreStage === 'completed' ? 'bg-emerald-500' : 'bg-sky-500'}"
            style="width: {restorePercent}%"
          ></div>
        </div>
        {#if restoreLogs.length > 0}
          <div class="max-h-36 overflow-y-auto space-y-0.5 font-mono text-[11px] text-slate-300 pt-1">
            {#each restoreLogs as entry}
              <div>
                <span class="text-slate-500">[{entry.ts}]</span>
                <span class="ml-1.5">{entry.message}</span>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {/if}
  </section>
  {/if}
</div>

{#if showTargetModal}
  <div role="dialog" aria-modal="true" aria-label="Create Backup Target" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <div class="w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl max-h-[90vh] overflow-y-auto">
      <div class="flex items-center justify-between">
        <h2 class="text-base font-semibold text-white">Create Backup Target</h2>
        <button
          type="button"
          onclick={() => (showTargetModal = false)}
          aria-label="Close modal"
          class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
        <div class="space-y-1">
          <label for="backup-target-name" class="block text-[11px] font-medium text-slate-400">Target Name</label>
          <input id="backup-target-name" bind:value={tName} placeholder="e.g. hub-backups or nas-restic" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
        <div class="space-y-1">
          <label for="backup-target-type" class="block text-[11px] font-medium text-slate-400">Target Type</label>
          <select id="backup-target-type" bind:value={tType} onchange={onTargetTypeChange} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            <option value="hub">Hub (Local on Hub — .tar.zst via WSS)</option>
            <option value="rest">Restic REST Server</option>
            <option value="sftp">SFTP (SSH)</option>
            <option value="smb">SMB Mount (Mount Check Required)</option>
            <option value="nfs">NFS Mount (Mount Check Required)</option>
            <option value="local">Local Path on Agent</option>
          </select>
        </div>
        <div class="space-y-1 md:col-span-2">
          <label for="backup-target-uri" class="block text-[11px] font-medium text-slate-400">{tType === 'hub' ? 'Hub Backup Directory' : 'Repository URI'}</label>
          <input id="backup-target-uri" bind:value={tURI} placeholder={tType === 'hub' ? './data/backups' : 'e.g. rest:https://nas:8000/repo'} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
        </div>
        {#if tType !== 'hub'}
          <div class="space-y-1 md:col-span-2">
            <label for="backup-restic-pass" class="block text-[11px] font-medium text-slate-400">Restic Repo Password</label>
            <input id="backup-restic-pass" type="password" bind:value={tResticPass} placeholder="Repository password" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          </div>
        {/if}
        {#if tType === 'smb' || tType === 'nfs' || tType === 'local'}
          <div class="space-y-1">
            <label for="backup-mount-root" class="block text-[11px] font-medium text-slate-400">Mount Root</label>
            <input id="backup-mount-root" bind:value={tMountRoot} placeholder="e.g. /mnt/nas" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
          </div>
          <div class="space-y-1">
            <label for="backup-marker-file" class="block text-[11px] font-medium text-slate-400">Marker File</label>
            <input id="backup-marker-file" bind:value={tMarker} placeholder=".pierward-backup-target" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
          </div>
        {:else if tType === 'rest'}
          <div class="space-y-1">
            <label for="backup-rest-user" class="block text-[11px] font-medium text-slate-400">REST Username (optional)</label>
            <input id="backup-rest-user" bind:value={tRestUser} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          </div>
          <div class="space-y-1">
            <label for="backup-rest-pass" class="block text-[11px] font-medium text-slate-400">REST Password (optional)</label>
            <input id="backup-rest-pass" type="password" bind:value={tRestPass} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          </div>
        {:else if tType === 'sftp'}
          <div class="space-y-1 md:col-span-2">
            <label for="backup-sftp-key" class="block text-[11px] font-medium text-slate-400">SFTP SSH Private Key (optional)</label>
            <textarea id="backup-sftp-key" bind:value={tSftpKey} rows="2" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"></textarea>
          </div>
        {/if}
      </div>

      {#if tType !== 'hub'}
        <label class="flex items-center gap-2 text-xs text-slate-300">
          <input type="checkbox" bind:checked={tRequireMount} />
          Enforce mandatory mountpoint check
        </label>
      {/if}

      <div class="flex justify-end gap-2 pt-2">
        <button type="button" onclick={() => (showTargetModal = false)} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-4 py-2 text-xs text-slate-200">
          Cancel
        </button>
        <button onclick={createTarget} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-4 py-2 text-xs font-semibold text-slate-950">
          Create Target
        </button>
      </div>
    </div>
  </div>
{/if}

{#if showPolicyModal}
  <div role="dialog" aria-modal="true" aria-label="Backup Policy" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <div bind:this={policyFormEl} class="w-full max-w-2xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl max-h-[90vh] overflow-y-auto text-xs">
      <div class="flex items-center justify-between">
        <h2 class="text-base font-semibold text-white">{editingPolicyId ? 'Edit Backup Policy' : 'Create Backup Policy'}</h2>
        <button
          type="button"
          onclick={() => (showPolicyModal = false)}
          aria-label="Close modal"
          class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <div class="space-y-1">
          <label for="bp-stack" class="block text-[11px] font-medium text-slate-400">Stack</label>
          <select id="bp-stack" bind:value={pStackId} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            {#if stacks.length === 0}
              <option value="">No stacks available</option>
            {:else}
              {#each stacks as st}<option value={st.id}>{st.name}</option>{/each}
            {/if}
          </select>
        </div>
        <div class="space-y-1">
          <label for="bp-target" class="block text-[11px] font-medium text-slate-400">Backup Target</label>
          <select id="bp-target" bind:value={pTargetId} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            {#if targets.length === 0}
              <option value="">No targets configured</option>
            {:else}
              {#each targets as tgt}<option value={tgt.id}>{tgt.name} ({tgt.type})</option>{/each}
            {/if}
          </select>
        </div>
        <div class="space-y-1">
          <label for="bp-preset" class="block text-[11px] font-medium text-slate-400">Schedule Preset</label>
          <select
            id="bp-preset"
            onchange={(e) => {
              const v = (e.currentTarget as HTMLSelectElement).value;
              if (v) pCron = v;
            }}
            class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100"
          >
            <option value="">Custom Cron</option>
            <option value="0 3 * * *">Daily at 03:00</option>
            <option value="0 0 * * *">Daily at 00:00</option>
            <option value="0 4 * * 0">Weekly (Sunday 04:00)</option>
            <option value="0 */6 * * *">Every 6 hours</option>
          </select>
        </div>
        <div class="space-y-1">
          <label for="bp-cron" class="block text-[11px] font-medium text-slate-400">Cron Schedule</label>
          <input id="bp-cron" bind:value={pCron} placeholder="0 3 * * *" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
        </div>
      </div>

      <div class="grid grid-cols-3 gap-3">
        <div class="space-y-1">
          <label for="bp-keep-daily" class="block text-[11px] font-medium text-slate-400">Keep Daily</label>
          <input id="bp-keep-daily" type="number" bind:value={pKeepDaily} min="0" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
        <div class="space-y-1">
          <label for="bp-keep-weekly" class="block text-[11px] font-medium text-slate-400">Keep Weekly</label>
          <input id="bp-keep-weekly" type="number" bind:value={pKeepWeekly} min="0" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
        <div class="space-y-1">
          <label for="bp-keep-monthly" class="block text-[11px] font-medium text-slate-400">Keep Monthly</label>
          <input id="bp-keep-monthly" type="number" bind:value={pKeepMonthly} min="0" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-4">
        <label class="flex items-center gap-2 text-slate-300">
          <input type="checkbox" bind:checked={pPrune} />
          Prune old snapshots (GFS retention)
        </label>
        <label class="flex items-center gap-2 text-slate-300">
          <input type="checkbox" bind:checked={pEnabled} />
          Enabled (run on schedule)
        </label>
      </div>

      <!-- Backup & Restore Script Hooks -->
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 space-y-3">
        <div class="flex items-center justify-between gap-2">
          <div>
            <div class="font-semibold text-slate-200">Backup &amp; Restore Script Hooks ({pHooks.length})</div>
            <div class="text-[11px] text-slate-400">
              Assign reusable script templates to specific services/containers for pre/post backup and restore.
            </div>
          </div>
          <button
            type="button"
            onclick={addPolicyHook}
            disabled={scripts.length === 0}
            class="rounded-lg border border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20 disabled:opacity-50 px-2.5 py-1 text-sky-300 font-medium"
          >
            + Add Hook
          </button>
        </div>

        {#if scripts.length === 0}
          <div class="text-[11px] text-slate-500">Create a script template in the Scripts tab first.</div>
        {:else if pHooks.length === 0}
          <div class="text-[11px] text-slate-500">No hooks assigned to this policy.</div>
        {:else}
          {@const stackServices = extractComposeServices(stacks.find((s) => s.id === pStackId)?.compose_yaml || '')}
          <div class="space-y-2.5">
            {#each pHooks as hook, idx (hook.id)}
              {@const tmpl = scripts.find((s) => s.id === hook.template_id)}
              <div class="rounded-lg border border-slate-800 bg-slate-900/90 p-2.5 space-y-2">
                <div class="grid grid-cols-1 md:grid-cols-12 gap-2 items-center">
                  <div class="md:col-span-3">
                    <label class="block text-[10px] text-slate-400 mb-0.5">Phase</label>
                    <select bind:value={hook.phase} class="w-full rounded border border-slate-700 bg-slate-950 px-2 py-1.5 text-slate-100">
                      <option value="pre_backup">Pre-Backup</option>
                      <option value="post_backup">Post-Backup</option>
                      <option value="pre_restore">Pre-Restore</option>
                      <option value="post_restore">Post-Restore</option>
                    </select>
                  </div>
                  <div class="md:col-span-4">
                    <label class="block text-[10px] text-slate-400 mb-0.5">Script Template</label>
                    <select
                      value={hook.template_id}
                      onchange={(e) => onHookTemplateChange(idx, (e.currentTarget as HTMLSelectElement).value)}
                      class="w-full rounded border border-slate-700 bg-slate-950 px-2 py-1.5 text-slate-100"
                    >
                      {#each scripts as sc}
                        <option value={sc.id}>{sc.name} ({sc.target})</option>
                      {/each}
                    </select>
                  </div>
                  <div class="md:col-span-3">
                    <label class="block text-[10px] text-slate-400 mb-0.5">Service / Container</label>
                    <input
                      list="policy-services-{idx}"
                      bind:value={hook.service}
                      placeholder={tmpl?.target === 'container' ? 'e.g. db_1' : 'optional'}
                      class="w-full rounded border border-slate-700 bg-slate-950 px-2 py-1.5 text-slate-100 font-mono"
                    />
                    <datalist id="policy-services-{idx}">
                      {#each stackServices as svc}
                        <option value={svc}></option>
                      {/each}
                    </datalist>
                  </div>
                  <div class="md:col-span-2 flex items-end justify-end gap-1 pt-4">
                    <button type="button" onclick={() => movePolicyHook(idx, -1)} disabled={idx === 0} class="rounded border border-slate-700 px-1.5 py-1 text-slate-300 disabled:opacity-30" title="Move up">↑</button>
                    <button type="button" onclick={() => movePolicyHook(idx, 1)} disabled={idx === pHooks.length - 1} class="rounded border border-slate-700 px-1.5 py-1 text-slate-300 disabled:opacity-30" title="Move down">↓</button>
                    <button type="button" onclick={() => removePolicyHook(idx)} class="rounded border border-rose-500/30 bg-rose-500/10 px-2 py-1 text-rose-300">×</button>
                  </div>
                </div>

                {#if (tmpl?.params?.length ?? 0) > 0}
                  <div class="grid grid-cols-1 md:grid-cols-3 gap-2 pt-1">
                    {#each tmpl?.params ?? [] as pdef}
                      <div>
                        <label class="block text-[10px] font-mono text-slate-400 mb-0.5">{pdef.name}</label>
                        <input
                          value={hook.params?.[pdef.name] ?? pdef.default_value ?? ''}
                          oninput={(e) => {
                            const val = (e.currentTarget as HTMLInputElement).value;
                            hook.params = { ...(hook.params ?? {}), [pdef.name]: val };
                          }}
                          placeholder={pdef.default_value || pdef.description || ''}
                          class="w-full rounded border border-slate-700 bg-slate-950 px-2 py-1 text-slate-100 font-mono text-[11px]"
                        />
                      </div>
                    {/each}
                  </div>
                {/if}

                <div class="flex flex-wrap items-center gap-4 text-[11px] text-slate-300">
                  <label class="flex items-center gap-1.5">
                    <input type="checkbox" bind:checked={hook.enabled} />
                    Enabled
                  </label>
                  {#if hook.phase === 'post_backup'}
                    <label class="flex items-center gap-1.5">
                      <input type="checkbox" bind:checked={hook.run_on_error} />
                      Run even if backup fails
                    </label>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </div>

      <div class="flex justify-end gap-2 pt-2">
        <button
          type="button"
          onclick={() => (showPolicyModal = false)}
          class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-4 py-2 text-slate-200"
        >
          Cancel
        </button>
        <button
          onclick={savePolicy}
          disabled={savingPolicy || !pStackId || !pTargetId}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-4 py-2 font-semibold text-slate-950"
        >
          {savingPolicy ? 'Saving...' : editingPolicyId ? 'Update Policy' : 'Create Policy'}
        </button>
      </div>
    </div>
  </div>
{/if}

{#if showScriptModal}
  <div role="dialog" aria-modal="true" aria-label="Script Template" class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-xs p-4">
    <div class="w-full max-w-3xl rounded-2xl border border-slate-700 bg-slate-900 p-5 space-y-4 shadow-2xl max-h-[90vh] overflow-y-auto text-xs">
      <div class="flex items-center justify-between">
        <h2 class="text-base font-semibold text-white">{editingScriptId ? 'Edit Script Template' : 'Create Script Template'}</h2>
        <button
          type="button"
          onclick={() => (showScriptModal = false)}
          aria-label="Close modal"
          class="rounded-lg p-1.5 text-slate-400 hover:text-white hover:bg-slate-800"
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <div class="space-y-1">
          <label for="sc-name" class="block text-[11px] font-medium text-slate-400">Template Name</label>
          <input id="sc-name" bind:value={sName} placeholder="e.g. PostgreSQL Dump to /backup" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
        <div class="space-y-1">
          <label for="sc-target" class="block text-[11px] font-medium text-slate-400">Execution Target</label>
          <select id="sc-target" bind:value={sTarget} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
            <option value="container">Inside Assigned Container (docker/podman exec)</option>
            <option value="host">Agent Host (runs directly on Agent machine)</option>
          </select>
        </div>
        <div class="space-y-1 md:col-span-2">
          <label for="sc-desc" class="block text-[11px] font-medium text-slate-400">Description</label>
          <input id="sc-desc" bind:value={sDesc} placeholder="Short description of what this script does" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
        <div class="space-y-1">
          <label for="sc-cat" class="block text-[11px] font-medium text-slate-400">Category</label>
          <input id="sc-cat" bind:value={sCategory} placeholder="postgres, mariadb, maintenance, custom" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        </div>
        <div class="grid grid-cols-2 gap-2">
          <div class="space-y-1">
            <label for="sc-shell" class="block text-[11px] font-medium text-slate-400">Shell</label>
            <input id="sc-shell" bind:value={sShell} placeholder="/bin/sh" class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
          </div>
          <div class="space-y-1">
            <label for="sc-timeout" class="block text-[11px] font-medium text-slate-400">Timeout (sec)</label>
            <input id="sc-timeout" type="number" min="5" bind:value={sTimeout} class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
          </div>
        </div>
      </div>

      <!-- Custom Parameters -->
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 space-y-2">
        <div class="flex items-center justify-between">
          <span class="font-semibold text-slate-200">Configurable Parameters</span>
          <button
            type="button"
            onclick={() => (sParams = [...sParams, { name: '', default_value: '', description: '' }])}
            class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2 py-1 text-[11px] text-slate-200"
          >
            + Add Parameter
          </button>
        </div>
        {#each sParams as param, i}
          <div class="grid grid-cols-12 gap-2 items-center">
            <input bind:value={param.name} placeholder="VAR_NAME" class="col-span-4 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono text-slate-100" />
            <input bind:value={param.default_value} placeholder="Default value" class="col-span-3 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono text-slate-100" />
            <input bind:value={param.description} placeholder="Description" class="col-span-4 rounded border border-slate-700 bg-slate-950 px-2 py-1 text-slate-100" />
            <button type="button" onclick={() => (sParams = sParams.filter((_, idx) => idx !== i))} class="col-span-1 rounded border border-rose-500/30 bg-rose-500/10 py-1 text-rose-300">×</button>
          </div>
        {/each}
      </div>

      <!-- Variable Reference -->
      <div class="rounded-xl border border-slate-800 bg-slate-950/70 p-3 space-y-2">
        <button type="button" onclick={() => (showVarHelp = !showVarHelp)} class="flex w-full items-center justify-between text-left font-semibold text-sky-300">
          <span>Available Environment Variables (PIERWARD_* &amp; Stack .env)</span>
          <span>{showVarHelp ? 'Hide' : 'Show'}</span>
        </button>
        {#if showVarHelp}
          <div class="grid grid-cols-1 md:grid-cols-2 gap-1.5 text-[11px] text-slate-300 font-mono pt-1">
            <div><span class="text-sky-300">$PIERWARD_SERVICE_NAME</span> — Assigned service</div>
            <div><span class="text-sky-300">$PIERWARD_CONTAINER_NAME</span> — Container name</div>
            <div><span class="text-sky-300">$PIERWARD_CONTAINER_ID</span> — Container ID</div>
            <div><span class="text-sky-300">$PIERWARD_STACK_NAME</span> — Stack name</div>
            <div><span class="text-sky-300">$PIERWARD_STACK_DIR</span> — Stack directory</div>
            <div><span class="text-sky-300">$PIERWARD_RUNTIME</span> — docker or podman</div>
            <div><span class="text-sky-300">$PIERWARD_HOOK_PHASE</span> — pre_backup, post_restore, ...</div>
            <div><span class="text-sky-300">Stack .env vars</span> — e.g. $POSTGRES_PASSWORD</div>
          </div>
        {/if}
      </div>

      <div class="space-y-1">
        <label for="sc-body" class="block text-[11px] font-medium text-slate-400">Script</label>
        <textarea
          id="sc-body"
          bind:value={sScript}
          rows="12"
          class="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono leading-relaxed"
        ></textarea>
      </div>

      <div class="flex justify-end gap-2 pt-2">
        <button type="button" onclick={() => (showScriptModal = false)} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-4 py-2 text-slate-200">
          Cancel
        </button>
        <button
          onclick={saveScriptTemplate}
          disabled={savingScript}
          class="rounded-lg bg-sky-500 hover:bg-sky-400 disabled:opacity-50 px-4 py-2 font-semibold text-slate-950"
        >
          {savingScript ? 'Saving...' : editingScriptId ? 'Update Template' : 'Create Template'}
        </button>
      </div>
    </div>
  </div>
{/if}
