<script lang="ts">
  import {
    api,
    type Agent,
    type BackupPolicy,
    type BackupRun,
    type BackupSnapshot,
    type BackupTarget,
    type NotificationChannel,
    type Stack,
  } from '../lib/api';
  import { toast } from '../lib/toast.svelte';

  interface Props {
    agents: Agent[];
  }

  let { agents }: Props = $props();

  let targets = $state<BackupTarget[]>([]);
  let policies = $state<BackupPolicy[]>([]);
  let runs = $state<BackupRun[]>([]);
  let stacks = $state<Stack[]>([]);
  let channels = $state<NotificationChannel[]>([]);
  let snapshots = $state<BackupSnapshot[]>([]);

  let error = $state('');
  let notice = $state('');

  // New target form
  let tName = $state('');
  let tType = $state<'rest' | 'sftp' | 'smb' | 'nfs' | 'local'>('rest');
  let tURI = $state('');
  let tMountRoot = $state('');
  let tMarker = $state('.pierward-backup-target');
  let tRequireMount = $state(false);
  let tResticPass = $state('');
  let tRestUser = $state('');
  let tRestPass = $state('');
  let tSftpKey = $state('');

  // New policy form
  let pStackId = $state('');
  let pTargetId = $state('');
  let pCron = $state('0 3 * * *');
  let pKeepDaily = $state(7);
  let pKeepWeekly = $state(4);
  let pKeepMonthly = $state(6);
  let pPrune = $state(true);

  // Snapshot browser & restore
  let snapTargetId = $state('');
  let snapStackId = $state('');
  let restoreSnapshotId = $state('');
  let restoreAgentId = $state('');
  let restoreTargetPath = $state('/tmp/pierward-restore');

  // Notification channel form
  let cName = $state('');
  let cType = $state<'webhook' | 'ntfy' | 'discord'>('webhook');
  let cEndpoint = $state('');
  let cSecret = $state('');

  async function loadAll() {
    error = '';
    try {
      const [tRes, pRes, rRes, sRes, cRes] = await Promise.all([
        api.listBackupTargets(),
        api.listBackupPolicies(),
        api.listBackupRuns(),
        api.listStacks(),
        api.listNotificationChannels(),
      ]);
      targets = tRes.targets ?? [];
      policies = pRes.policies ?? [];
      runs = rRes.runs ?? [];
      stacks = sRes.stacks ?? [];
      channels = cRes.channels ?? [];
      if (!pStackId && stacks.length > 0) pStackId = stacks[0].id;
      if (!pTargetId && targets.length > 0) pTargetId = targets[0].id;
      if (!snapTargetId && targets.length > 0) snapTargetId = targets[0].id;
      if (!restoreAgentId && agents.length > 0) restoreAgentId = agents[0].id;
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
        mount_root: tMountRoot.trim() || undefined,
        marker_file: tMarker.trim() || undefined,
        require_mountpoint: tRequireMount || tType === 'smb' || tType === 'nfs',
        restic_password: tResticPass,
        rest_username: tRestUser.trim() || undefined,
        rest_password: tRestPass || undefined,
        sftp_key: tSftpKey.trim() || undefined,
      });
      tName = '';
      tURI = '';
      tResticPass = '';
      tRestPass = '';
      tSftpKey = '';
      notice = 'Backup target created.';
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
      notice = `Target OK (${res.result.restic_version || 'restic'}) — ${res.result.message || 'ready'}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Target test failed';
    }
  }

  async function runMaintenance(targetId: string, action: 'check' | 'unlock') {
    const agentId = restoreAgentId || agents[0]?.id;
    if (!agentId) {
      error = 'No agent selected.';
      return;
    }
    if (action === 'unlock' && !confirm('Really remove stale locks from the Restic repository?')) return;
    error = '';
    notice = '';
    try {
      const res = await api.backupMaintenance({
        agent_id: agentId,
        target_id: targetId,
        action,
        read_data_subset: action === 'check' ? '5%' : undefined,
      });
      notice = `Maintenance (${res.result.action}) completed: ${res.result.output || 'OK'}`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Maintenance failed';
    }
  }

  async function createPolicy() {
    error = '';
    notice = '';
    try {
      await api.createBackupPolicy({
        stack_id: pStackId,
        target_id: pTargetId,
        schedule_cron: pCron.trim(),
        keep_daily: Number(pKeepDaily),
        keep_weekly: Number(pKeepWeekly),
        keep_monthly: Number(pKeepMonthly),
        prune: pPrune,
        enabled: true,
      });
      notice = 'Backup policy saved.';
      await loadAll();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to create policy';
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

  async function executeRestore() {
    error = '';
    notice = '';
    try {
      const res = await api.restoreBackup({
        agent_id: restoreAgentId,
        target_id: snapTargetId,
        snapshot_id: restoreSnapshotId.trim(),
        target_path: restoreTargetPath.trim(),
      });
      notice = `Snapshot ${res.result.snapshot_id} restored to ${res.result.target_path}.`;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Restore failed';
    }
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
  });

  $effect(() => {
    if (error) toast.error(error);
  });

  $effect(() => {
    if (notice) toast.success(notice);
  });
</script>

<div class="space-y-6">
  {#if error}
    <div class="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-xs text-rose-300">{error}</div>
  {/if}
  {#if notice}
    <div class="rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-300">{notice}</div>
  {/if}

  <!-- 1. Restic Backup-Ziele -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div>
      <h2 class="text-base font-semibold text-white">Restic Backup Targets</h2>
      <p class="text-xs text-slate-400">
        Credentials are encrypted with <code>age</code>. For <code>smb</code>/<code>nfs</code>, the agent strictly verifies mountpoint and marker file.
      </p>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
      <input bind:value={tName} placeholder="Name (e.g. nas-restic)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <select bind:value={tType} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
        <option value="rest">Restic REST Server</option>
        <option value="sftp">SFTP (SSH)</option>
        <option value="smb">SMB Mount (Mount Check Required)</option>
        <option value="nfs">NFS Mount (Mount Check Required)</option>
        <option value="local">Local Path</option>
      </select>
      <input bind:value={tURI} placeholder="URI (e.g. rest:https://nas:8000/repo)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <input type="password" bind:value={tResticPass} placeholder="Restic Repo Password" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      {#if tType === 'smb' || tType === 'nfs' || tType === 'local'}
        <input bind:value={tMountRoot} placeholder="Mount root (e.g. /mnt/nas)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        <input bind:value={tMarker} placeholder="Marker file (.pierward-backup-target)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      {:else if tType === 'rest'}
        <input bind:value={tRestUser} placeholder="REST Username (optional)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
        <input type="password" bind:value={tRestPass} placeholder="REST Password (optional)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      {:else if tType === 'sftp'}
        <textarea bind:value={tSftpKey} rows="2" placeholder="SFTP SSH Private Key (optional)" class="md:col-span-2 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono"></textarea>
      {/if}
    </div>

    <div class="flex flex-wrap items-center justify-between gap-2">
      <label class="flex items-center gap-2 text-xs text-slate-300">
        <input type="checkbox" bind:checked={tRequireMount} />
        Enforce mandatory mountpoint check
      </label>
      <button onclick={createTarget} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3.5 py-2 text-xs font-semibold text-slate-950">
        Create Backup Target
      </button>
    </div>

    <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
      {#each targets as tgt}
        <div class="rounded-xl border border-slate-800 bg-slate-950 p-3.5 space-y-2 text-xs">
          <div class="flex items-center justify-between">
            <div>
              <strong class="text-white">{tgt.name}</strong>
              <span class="ml-2 rounded border border-slate-700 px-1.5 py-0.5 text-[10px] uppercase text-slate-300">{tgt.type}</span>
            </div>
            <button onclick={() => api.deleteBackupTarget(tgt.id).then(loadAll)} class="text-rose-400 hover:text-rose-300">Delete</button>
          </div>
          <div class="font-mono text-[11px] text-slate-400 break-all">{tgt.uri}</div>
          <div class="flex flex-wrap gap-1.5 pt-1">
            <button onclick={() => testTarget(tgt.id)} class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200">Test</button>
            <button onclick={() => runMaintenance(tgt.id, 'check')} class="rounded border border-slate-700 bg-slate-900 hover:bg-slate-800 px-2.5 py-1 text-slate-200">Check (5%)</button>
            <button onclick={() => runMaintenance(tgt.id, 'unlock')} class="rounded border border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20 px-2.5 py-1 text-amber-200">Unlock</button>
          </div>
        </div>
      {/each}
    </div>
  </section>

  <!-- 2. Backup Policies & Runs -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <h2 class="text-base font-semibold text-white">Backup Policies &amp; Schedules</h2>
    <div class="grid grid-cols-1 md:grid-cols-6 gap-2 text-xs">
      <select bind:value={pStackId} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
        {#each stacks as st}<option value={st.id}>{st.name}</option>{/each}
      </select>
      <select bind:value={pTargetId} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
        {#each targets as tgt}<option value={tgt.id}>{tgt.name}</option>{/each}
      </select>
      <input bind:value={pCron} placeholder="0 3 * * *" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
      <input type="number" bind:value={pKeepDaily} min="0" placeholder="Daily" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <input type="number" bind:value={pKeepWeekly} min="0" placeholder="Weekly" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <button onclick={createPolicy} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-2 font-semibold text-slate-950">Create Policy</button>
    </div>

    <div class="space-y-2">
      {#each policies as pol}
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950 px-3.5 py-2.5 text-xs">
          <div>
            <strong class="text-white">{pol.stack_name || pol.stack_id}</strong> → <span class="text-sky-300">{pol.target_name || pol.target_id}</span>
            <span class="ml-2 font-mono text-slate-400">[{pol.schedule_cron || 'manual'}]</span>
            <span class="ml-2 text-slate-500">GFS: {pol.keep_daily}d / {pol.keep_weekly}w / {pol.keep_monthly}m</span>
          </div>
          <div class="flex gap-2">
            <button onclick={() => runNow(pol.id)} class="rounded bg-emerald-500 hover:bg-emerald-400 px-2.5 py-1 font-semibold text-slate-950">Backup Now</button>
            <button onclick={() => api.deleteBackupPolicy(pol.id).then(loadAll)} class="rounded border border-rose-500/30 px-2.5 py-1 text-rose-300 hover:bg-rose-500/10">Remove</button>
          </div>
        </div>
      {/each}
    </div>

    <h3 class="text-xs font-semibold text-slate-300 pt-2">Recent Backup Runs</h3>
    <div class="space-y-1.5 max-h-56 overflow-y-auto">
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
      {/each}
    </div>
  </section>

  <!-- 3. Snapshot Browser & Restore -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-base font-semibold text-white">Snapshot Browser &amp; Restore</h2>
      <div class="flex flex-wrap gap-2 text-xs">
        <select bind:value={snapTargetId} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
          {#each targets as tgt}<option value={tgt.id}>{tgt.name}</option>{/each}
        </select>
        <select bind:value={snapStackId} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100">
          <option value="">All Stacks</option>
          {#each stacks as st}<option value={st.id}>{st.name}</option>{/each}
        </select>
        <button onclick={loadSnapshots} class="rounded-lg border border-slate-700 bg-slate-800 hover:bg-slate-700 px-3 py-1.5 text-slate-100">Load Snapshots</button>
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
            <button onclick={() => (restoreSnapshotId = sn.short_id || sn.id)} class="rounded border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 text-sky-200 hover:bg-sky-500/20">Select for Restore</button>
          </div>
        {/each}
      </div>
    {/if}

    <div class="grid grid-cols-1 md:grid-cols-4 gap-2 text-xs">
      <select bind:value={restoreAgentId} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
        {#each agents as ag}<option value={ag.id}>{ag.name} ({ag.status})</option>{/each}
      </select>
      <input bind:value={restoreSnapshotId} placeholder="Snapshot ID (or latest)" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
      <input bind:value={restoreTargetPath} placeholder="Target path on agent" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 font-mono" />
      <button onclick={executeRestore} class="rounded-lg bg-amber-500 hover:bg-amber-400 px-3 py-2 font-semibold text-slate-950">Restore Snapshot</button>
    </div>
  </section>

  <!-- 4. Alert Channels -->
  <section class="rounded-2xl border border-slate-800 bg-slate-900/70 p-5 space-y-4">
    <h2 class="text-base font-semibold text-white">Failure Notifications (Alerts)</h2>
    <div class="grid grid-cols-1 md:grid-cols-5 gap-2 text-xs">
      <input bind:value={cName} placeholder="Channel Name" class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <select bind:value={cType} class="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100">
        <option value="webhook">Webhook (JSON)</option>
        <option value="ntfy">Ntfy</option>
        <option value="discord">Discord</option>
      </select>
      <input bind:value={cEndpoint} placeholder="https://ntfy.sh/pierward" class="md:col-span-2 rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100" />
      <button onclick={createChannel} class="rounded-lg bg-sky-500 hover:bg-sky-400 px-3 py-2 font-semibold text-slate-950">Create Channel</button>
    </div>
    <div class="space-y-1.5">
      {#each channels as ch}
        <div class="flex items-center justify-between rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 text-xs">
          <div>
            <strong class="text-white">{ch.name}</strong>
            <span class="ml-2 uppercase text-[10px] text-slate-400">{ch.type}</span>
            <span class="ml-2 text-slate-500">{ch.endpoint}</span>
          </div>
          <div class="flex gap-2">
            <button onclick={() => testChannel(ch.id)} class="rounded border border-slate-700 px-2.5 py-1 text-slate-200 hover:bg-slate-800">Test</button>
            <button onclick={() => api.deleteNotificationChannel(ch.id).then(loadAll)} class="rounded border border-rose-500/30 px-2.5 py-1 text-rose-300 hover:bg-rose-500/10">Delete</button>
          </div>
        </div>
      {/each}
    </div>
  </section>
</div>
