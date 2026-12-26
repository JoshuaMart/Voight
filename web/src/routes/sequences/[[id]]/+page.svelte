<script lang="ts">
	import type { Pane } from 'paneforge';
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import ActorMark from '#lib/components/ActorMark.svelte';
	import ExchangePanel from '#lib/components/ExchangePanel.svelte';
	import Timeline from '#lib/components/Timeline.svelte';
	import * as Resizable from '#lib/components/ui/resizable/index.js';
	import { keyed, repeat } from '#lib/actions.js';
	import { actor, date, millis, time } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import { sizes } from '#lib/panes.js';
	import { countsOf } from '#lib/sequence.js';
	import { sequences } from '#lib/sequences.svelte.js';

	let selected = $state(''); // the exchange shown
	let tab = $state('content');
	let wide = $state(false);
	let top = $state<Pane>();
	let list = $state<HTMLElement>();
	let room = $state(0);

	let project = '';
	$effect(() => {
		if (!history.project || !history.version) return;
		untrack(() => {
			if (project && project !== history.project) goto('/sequences', { replaceState: true });
			if (project !== history.project) sequences.reset();
			project = history.project;
			sequences.refresh();
		});
	});

	// Without a name, the last one is shown.
	const id = $derived(page.params.id ?? sequences.all[0]?.id ?? '');
	$effect(() => {
		const asked = id;
		if (history.project) untrack(() => (close(), sequences.open(asked)));
	});
	$effect(() => {
		if (id && sequences.loaded) list?.querySelector(`[data-id="${id}"]`)?.scrollIntoView({ block: 'nearest' });
	});

	function close() {
		selected = '';
		wide = false;
	}

	function open(exchange: string) {
		if (exchange === selected) return close();
		selected = exchange;
		tab = 'content';
		// The next sequence does not take the place of the one that is read.
		if (!page.params.id) goto('/sequences/' + id, { replaceState: true, reset: false });
	}

	function step(by: 1 | -1) {
		const at = sequences.all.findIndex((s) => s.id === id);
		const next = sequences.all[at + by];
		if (next) goto('/sequences/' + next.id);
	}

	function resize() {
		wide = !wide;
		if (wide) top?.collapse();
		else top?.expand();
	}

	const key = (event: KeyboardEvent) =>
		keyed(event, {
			ArrowDown: () => step(1),
			ArrowUp: () => step(-1),
			...(selected ? { Escape: close, ' ': resize, r: () => repeat(selected) } : {})
		});

	const scrolled = () => {
		if (list && list.scrollHeight - list.scrollTop - room < 1000) sequences.older();
	};
</script>

<svelte:window onkeydown={key} />

<div class="flex h-full flex-col">
	<header class="flex h-[52px] shrink-0 items-center border-b px-4"><h1 class="text-sm font-semibold">Sequences</h1></header>
	{#if sequences.error}
		<p class="text-muted-foreground px-4 py-3">{sequences.error}</p>
	{:else if sequences.loaded && sequences.all.length === 0 && !page.params.id}
		<div class="text-muted-foreground space-y-2 px-4 py-3">
			<p>No sequence yet. One plays several requests with an exact timing, over one or several connections: a race, a smuggling attempt.</p>
			<p>An agent makes them, or <code class="text-foreground font-mono text-xs">voight sequence FILE</code>.</p>
		</div>
	{:else}
		<div class="grid min-h-0 flex-1 grid-cols-[230px_minmax(0,1fr)] min-[1400px]:grid-cols-[270px_minmax(0,1fr)]">
			<nav bind:this={list} bind:clientHeight={room} onscroll={scrolled} class="min-h-0 overflow-y-auto border-r" aria-label="Sequences">
				{#each sequences.all as s (s.id)}
					<a href="/sequences/{s.id}" data-id={s.id} aria-current={s.id === id ? 'true' : undefined} class={['hover:bg-muted/50 block border-b border-border/60 px-4 py-2 leading-5 outline-none', s.id === id && 'bg-muted hover:bg-muted']}>
						<span class="flex items-center gap-2"><span class="text-muted-foreground">{s.id}</span><ActorMark actor={s.actor} /><span class="truncate">{actor(s.actor)}</span><span class="text-muted-foreground ml-auto" title={date(s.at)}>{time(s.at)}</span></span>
						<span class="block truncate" title={countsOf(s.statuses)}>{s.outcome === 'running' ? 'running' : ['unopened', 'refused'].includes(s.outcome) ? 'not sent' : countsOf(s.statuses) || 'no request'}</span>
						<span class="text-muted-foreground block truncate" title={s.host}>{s.host}{s.outcome === 'running' ? '' : ', ' + millis(s.duration_ms)}</span>
					</a>
				{/each}
			</nav>
			<Resizable.PaneGroup direction="vertical" autoSaveId="voight-sequence" storage={sizes} class="min-h-0">
				<Resizable.Pane bind:this={top} order={1} defaultSize={50} minSize={15} collapsible collapsedSize={0}>
					{#if sequences.missing}<p class="text-muted-foreground px-4 py-3">{sequences.missing}</p>
					{:else if sequences.shown}<Timeline sequence={sequences.shown} chosen={selected} {open} />{/if}
				</Resizable.Pane>
				{#if selected}
					<Resizable.Handle class="bg-input" />
					<Resizable.Pane order={2} defaultSize={50} minSize={20}><ExchangePanel id={selected} bind:tab {wide} show={(next) => (next ? (selected = next) : close())} {resize} {repeat} /></Resizable.Pane>
				{/if}
			</Resizable.PaneGroup>
		</div>
	{/if}
</div>
