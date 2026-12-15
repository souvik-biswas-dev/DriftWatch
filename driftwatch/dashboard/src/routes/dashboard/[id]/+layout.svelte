<script lang="ts">
	import { onMount } from 'svelte';
	import { fade } from 'svelte/transition';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import { toast } from 'svelte-sonner';

	import { api, ApiClientError } from '$lib/api';
	import { timeAgo } from '$lib/utils';
	import type { Project, Snapshot, DriftEvent, User } from '$lib/types';

	let project: Project | null = null;
	let snapshot: Snapshot | null = null;
	let drifts: DriftEvent[] = [];
	let loading = true;
	let me: User | null = null;
	let emailBusy = false;
	let testBusy = false;

	// Route is /dashboard/[id], so params.id is always present at runtime; the
	// ?? '' satisfies SvelteKit's string | undefined param typing.
	$: projectId = $page.params.id ?? '';

	async function load() {
		loading = true;
		try {
			const [detail, ds, u] = await Promise.all([
				api.getProject(projectId),
				api.listDrifts(projectId),
				api.me().catch(() => null)
			]);
			me = u;
			project = detail.project;
			snapshot = detail.latest_snapshot;
			drifts = ds ?? [];
		} catch (e) {
			const msg = e instanceof ApiClientError ? e.message : 'failed to load project';
			toast.error(msg);
			project = null;
			drifts = [];
		} finally {
			loading = false;
		}
	}

	async function toggleEmail() {
		if (!project || emailBusy) return;
		emailBusy = true;
		try {
			const updated = await api.updateProject(project.id, { email_alerts: !project.email_alerts });
			project = { ...project, ...updated };
			toast.success(project.email_alerts ? 'Email alerts on' : 'Email alerts off');
		} catch (e) {
			toast.error(e instanceof ApiClientError ? e.message : 'failed to update email alerts');
		} finally {
			emailBusy = false;
		}
	}

	async function sendTest() {
		if (!project || testBusy) return;
		testBusy = true;
		try {
			const r = await api.sendTestEmail(project.id);
			toast.success(`Test email sent to ${r.sent_to}`);
		} catch (e) {
			toast.error(e instanceof ApiClientError ? e.message : 'failed to send test email');
		} finally {
			testBusy = false;
		}
	}

	async function handleDelete() {
		if (!project) return;
		if (!confirm(`Delete project "${project.name}"? This cannot be undone.`)) return;
		try {
			await api.deleteProject(project.id);
			toast.success('Project deleted');
			goto('/dashboard');
		} catch (e) {
			const msg = e instanceof ApiClientError ? e.message : 'failed to delete project';
			toast.error(msg);
		}
	}

	$: driftsToday = drifts.filter((d) => {
		const created = new Date(d.created_at).getTime();
		return Date.now() - created < 24 * 60 * 60 * 1000;
	}).length;

	$: criticalToday = drifts.filter((d) => {
		const created = new Date(d.created_at).getTime();
		return Date.now() - created < 24 * 60 * 60 * 1000 && d.severity === 'critical';
	}).length;

	onMount(load);
</script>

<div class="flex min-h-screen bg-[#0a0a0a]">
	<!-- Sidebar -->
	<aside class="hidden w-72 shrink-0 flex-col border-r border-neutral-900 bg-[#0c0c0c] md:flex">
		<div class="border-b border-neutral-900 px-6 py-5">
			<button
				type="button"
				on:click={() => goto('/dashboard')}
				class="mb-5 flex items-center gap-2 font-mono text-xs text-neutral-500 transition-colors hover:text-[#00ff88]"
			>
				<svg width="14" height="14" viewBox="0 0 14 14" fill="none">
					<path d="M9 3L5 7l4 4" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
				</svg>
				Back to projects
			</button>

			{#if loading}
				<div class="h-6 w-32 rounded skeleton-shimmer"></div>
				<div class="mt-2 h-3 w-40 rounded skeleton-shimmer"></div>
			{:else if project}
				<div in:fade={{ duration: 200 }}>
					<h2 class="truncate font-mono text-lg font-bold text-white">{project.name}</h2>
					<div class="mt-1 truncate font-mono text-xs text-neutral-500">
						{project.repo_owner}/{project.repo_name}
					</div>
					<div class="mt-1 font-mono text-xs text-neutral-600">
						<span class="text-neutral-700">branch:</span> {project.repo_branch}
					</div>
				</div>
			{:else}
				<div class="font-mono text-sm text-red-400">Project not found</div>
			{/if}
		</div>

		<div class="flex-1 space-y-4 px-6 py-6">
			<div class="font-mono text-xs uppercase tracking-widest text-neutral-600">Stats</div>

			<div class="rounded-lg border border-neutral-900 bg-[#111] p-4">
				<div class="font-mono text-xs text-neutral-500">Drifts (24h)</div>
				<div class="mt-1 font-mono text-2xl font-bold text-white">{driftsToday}</div>
				{#if criticalToday > 0}
					<div class="mt-2 inline-flex items-center gap-1.5 font-mono text-xs text-red-400">
						<span class="h-1.5 w-1.5 rounded-full bg-red-400 pulse-critical"></span>
						{criticalToday} critical
					</div>
				{/if}
			</div>

			<div class="rounded-lg border border-neutral-900 bg-[#111] p-4">
				<div class="font-mono text-xs text-neutral-500">Last check</div>
				<div class="mt-1 font-mono text-sm text-white">
					{project?.last_scanned_at
						? timeAgo(project.last_scanned_at)
						: snapshot
							? timeAgo(snapshot.taken_at)
							: 'never'}
				</div>
			</div>

			{#if project}
				<div class="rounded-lg border border-neutral-900 bg-[#111] p-4">
					<div class="font-mono text-xs text-neutral-500">Source</div>
					<div class="mt-1 truncate font-mono text-xs text-neutral-300" title="Live state pushed by the DriftWatch agent">
						agent push
					</div>
				</div>

				<div class="rounded-lg border border-neutral-900 bg-[#111] p-4">
					<div class="font-mono text-xs text-neutral-500">Agent</div>
					<div class="mt-1 flex items-center gap-2 font-mono text-xs {project.agent_connected ? 'text-green-400' : 'text-amber-400'}">
						<span class="h-1.5 w-1.5 rounded-full {project.agent_connected ? 'bg-green-400' : 'bg-amber-400'}"></span>
						{project.agent_connected ? 'connected' : project.last_agent_seen_at ? 'offline' : 'never connected'}
					</div>
					{#if project.last_agent_seen_at}
						<div class="mt-1 font-mono text-xs text-neutral-600">last seen {timeAgo(project.last_agent_seen_at)}</div>
					{/if}
				</div>

				<div class="rounded-lg border border-neutral-900 bg-[#111] p-4">
					<div class="flex items-center justify-between">
						<div class="font-mono text-xs text-neutral-500">Email alerts</div>
						{#if me?.email_enabled && me?.email}
							<button
								type="button"
								role="switch"
								aria-checked={!!project.email_alerts}
								aria-label="Toggle email alerts"
								disabled={emailBusy}
								on:click={toggleEmail}
								class="relative h-5 w-9 rounded-full transition-colors disabled:opacity-50 {project.email_alerts ? 'bg-[#00ff88]' : 'bg-neutral-700'}"
							>
								<span class="absolute top-0.5 h-4 w-4 rounded-full bg-[#0a0a0a] transition-all {project.email_alerts ? 'left-[18px]' : 'left-0.5'}"></span>
							</button>
						{/if}
					</div>
					{#if !me}
						<div class="mt-1 font-mono text-xs text-neutral-600">…</div>
					{:else if !me.email_enabled}
						<div class="mt-1 font-mono text-xs text-neutral-600">Not configured on this server</div>
					{:else if !me.email}
						<div class="mt-1 font-mono text-xs text-amber-400">No email on your GitHub account</div>
					{:else}
						<div class="mt-1 truncate font-mono text-xs text-neutral-300" title={me.email}>
							{project.email_alerts ? `to ${me.email}` : 'off'}
						</div>
						{#if project.email_alerts}
							<button
								type="button"
								on:click={sendTest}
								disabled={testBusy}
								class="mt-3 rounded border border-neutral-800 px-2 py-1 font-mono text-xs text-neutral-300 transition-colors hover:border-[#00ff88] hover:text-[#00ff88] disabled:opacity-50"
							>
								{testBusy ? 'Sending…' : 'Send test email'}
							</button>
						{/if}
					{/if}
				</div>
			{/if}
		</div>

		{#if project}
			<div class="border-t border-neutral-900 px-6 py-4">
				<button
					type="button"
					on:click={handleDelete}
					class="w-full rounded-md border border-red-900/50 px-3 py-2 font-mono text-xs text-red-400 transition-colors hover:bg-red-500/10"
				>
					Delete Project
				</button>
			</div>
		{/if}
	</aside>

	<!-- Mobile back -->
	<div class="md:hidden">
		<header class="flex items-center gap-3 border-b border-neutral-900 px-4 py-3">
			<button
				type="button"
				on:click={() => goto('/dashboard')}
				aria-label="Back"
				class="text-neutral-400 hover:text-white"
			>
				<svg width="20" height="20" viewBox="0 0 20 20" fill="none">
					<path d="M13 5l-5 5 5 5" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
				</svg>
			</button>
			<div class="min-w-0 flex-1">
				<div class="truncate font-mono text-sm font-semibold">{project?.name ?? '…'}</div>
			</div>
		</header>
	</div>

	<main class="flex-1 overflow-x-hidden">
		<slot />
	</main>
</div>
