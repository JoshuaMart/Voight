<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount, untrack } from 'svelte';
	import { keyed, repeat } from '#lib/actions.js';
	import { activity, exchangeOf, type Line } from '#lib/activity.svelte.js';
	import ActivityList from '#lib/components/ActivityList.svelte';
	import ActorMark from '#lib/components/ActorMark.svelte';
	import ExchangePanel from '#lib/components/ExchangePanel.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Resizable from '#lib/components/ui/resizable/index.js';
	import { span } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import { sizes } from '#lib/panes.js';
	import { project } from '#lib/project.svelte.js';
	import { Split } from '#lib/split.svelte.js';

	const kinds = [
		['', 'All'],
		['send', 'Sends'],
		['note', 'Notes'],
		['callback', 'Callbacks'],
		['failed', 'Failures'],
		['configure', 'Settings'],
		['read', 'Reads']
	];

	const name = $derived(page.params.name ?? '');
	const agent = $derived(activity.agents.find((a) => a.name === name));

	let now = $state(Date.now());
	let selected = $state(''); // the exchange shown
	let line = $state(''); // the line that it comes from
	let tab = $state('content');
	const split = new Split(() => !!selected);

	onMount(() => {
		const tick = setInterval(() => (now = Date.now()), 1000);
		return () => (clearInterval(tick), activity.open(''));
	});

	$effect(() => {
		const opened = name;
		if (project.name) untrack(() => (close(), activity.open(opened)));
	});

	const close = () => void (selected = line = '');

	/** Shows an exchange. That of a callback opens on what came back. */
	function open(from: Line, id = exchangeOf(from)) {
		if (!id) return;
		if (from.key === line && id === selected) return close();
		line = from.key;
		selected = id;
		tab = from.callback ? 'callbacks' : 'content';
	}

	function step(by: 1 | -1) {
		const all = activity.lines.filter(exchangeOf);
		const at = all.findIndex((l) => l.key === line);
		const next = at < 0 ? all[0] : all[at + by];
		if (next) open(next);
	}

	const key = (event: KeyboardEvent) =>
		keyed(event, {
			ArrowDown: () => step(1),
			ArrowUp: () => step(-1),
			...(selected ? { Escape: close, ' ': split.resize, r: () => repeat(selected) } : {})
		});

	function inHistory() {
		history.set({ actor: 'agent:' + name, host: '', status: '', text: '' });
		goto('/');
	}
</script>

<svelte:window onkeydown={key} />

<div class="flex h-full flex-col">
	<header class="flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4 whitespace-nowrap">
		{#if !name}
			<h1 class="text-sm font-semibold">Agents</h1>
		{:else}
			<h1 class="mr-2 flex items-center gap-2 text-sm font-semibold"><ActorMark actor={'agent:' + name} />{name}</h1>
			{#if agent}
				{#if agent.in_clear}<span class="mr-2 rounded-md border px-1.5 py-0.5 text-xs" title="It reads cookies and tokens. To hide them: voight agents mask {name}">secrets in clear</span>{/if}
				<p class="min-w-0 truncate" aria-live="polite">
					{#if agent.running?.length}
						{const c = $derived(agent.running[0])}
						<span class="text-muted-foreground tabular-nums" aria-hidden="true">for {span(now - Date.parse(c.at))}{#if agent.running.length > 1}, with {agent.running.length - 1} more{/if}:</span>
						{c.name} {c.about ?? ''} <span class="text-muted-foreground">{c.asked ?? ''}</span>
					{:else}<span class="text-muted-foreground">last call {span(now - Date.parse(agent.last))} ago</span>{/if}
				</p>
				<span class="ml-auto"></span>
				{#each kinds as [kind, label] (kind)}
					<button class={['text-muted-foreground hover:text-foreground h-8 rounded-lg px-2.5', activity.kind === kind && 'bg-muted text-foreground']} aria-pressed={activity.kind === kind} onclick={() => (close(), activity.open(name, kind))}>{label}</button>
				{/each}
			{/if}
		{/if}
	</header>
	{#if !name}
		<div class="text-muted-foreground space-y-2 px-4 py-3">
			<p>No agent made a call in this project yet.</p>
			<p><code class="text-foreground font-mono text-xs">voight agents create claude</code> makes one, and prints the line that connects Claude Code to it.</p>
			<p>It does not see cookies or tokens. <code class="text-foreground font-mono text-xs">voight agents unmask claude</code> shows them to it.</p>
		</div>
	{:else if activity.error}
		<p class="text-muted-foreground px-4 py-3">{activity.error}</p>
	{:else if !agent && activity.loaded}
		<div class="text-muted-foreground px-4 py-3">
			<p>No call of {name} is kept in this project.</p>
			{#if history.agents.includes('agent:' + name)}<Button variant="outline" class="mt-3" onclick={inHistory}>What it sent, in the history</Button>{/if}
		</div>
	{:else}
		<Resizable.PaneGroup direction="vertical" autoSaveId="voight-agent" storage={sizes} class="min-h-0 flex-1">
			<Resizable.Pane bind:this={split.pane} onCollapse={split.hidden} onExpand={split.shown} order={1} defaultSize={48} minSize={15} collapsible collapsedSize={0}><ActivityList {line} {open} {now} /></Resizable.Pane>
			{#if selected}
				<Resizable.Handle class="bg-input" />
				<Resizable.Pane order={2} defaultSize={52} minSize={20}><ExchangePanel id={selected} bind:tab wide={split.wide} show={(id) => (id ? (selected = id) : close())} resize={split.resize} {repeat} /></Resizable.Pane>
			{/if}
		</Resizable.PaneGroup>
	{/if}
</div>
