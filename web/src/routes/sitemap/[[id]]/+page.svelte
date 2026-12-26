<script lang="ts">
	import SearchIcon from '@lucide/svelte/icons/search';
	import type { Pane } from 'paneforge';
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import RouteList from '#lib/components/RouteList.svelte';
	import RoutePanel from '#lib/components/RoutePanel.svelte';
	import * as InputGroup from '#lib/components/ui/input-group/index.js';
	import * as Resizable from '#lib/components/ui/resizable/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import { keyed, repeat } from '#lib/actions.js';
	import { history, none } from '#lib/history.svelte.js';
	import { sizes } from '#lib/panes.js';
	import { sitemap } from '#lib/sitemap.svelte.js';

	let wide = $state(false);
	let text = $state('');
	let field = $state<HTMLInputElement | null>(null);
	let list = $state<Pane>();

	let project = '';
	$effect(() => {
		if (!history.project || !history.version) return;
		untrack(() => {
			if (project && project !== history.project) goto('/sitemap', { replaceState: true });
			project = history.project;
			sitemap.follow();
		});
	});

	const id = $derived(page.params.id ?? '');
	$effect(() => {
		const asked = id;
		if (history.project) untrack(() => sitemap.open(asked));
		if (!asked && wide) resize();
	});

	const c = $derived(sitemap.coverage);
	const questions = $derived([
		{ left: '', name: 'All', count: c?.routes },
		{ left: 'route', name: 'Never replayed', count: c?.not_replayed },
		{ left: 'parameter', name: 'Parameters not tried', count: c?.not_tried },
		{ left: 'identity', name: 'Identity not used', count: c?.not_called },
		...(c?.probed || sitemap.asked.left === 'probed' ? [{ left: 'probed', name: 'Nothing there', count: c?.probed }] : [])
	]);

	$effect(() => {
		text = sitemap.asked.path;
	});
	let wait: ReturnType<typeof setTimeout>;
	function typed() {
		clearTimeout(wait);
		const path = text;
		wait = setTimeout(() => sitemap.set({ path }), 250);
	}

	const show = (route: string) => goto('/sitemap' + (route && '/' + route), { reset: false });

	// The rows are named by an example, which may change with the traffic.
	const at = $derived(sitemap.shown ? sitemap.routes.findIndex((r) => r.example === sitemap.shown!.example) : -1);
	function step(by: 1 | -1) {
		const next = sitemap.routes[at < 0 ? 0 : at + by];
		if (next) show(next.example);
	}

	function resize() {
		wide = !wide;
		if (wide) list?.collapse();
		else list?.expand();
	}

	function exchanges() {
		history.set({ ...none, route: id });
		goto('/');
	}

	const key = (event: KeyboardEvent) =>
		keyed(event, {
			ArrowDown: () => step(1),
			ArrowUp: () => step(-1),
			'/': () => field?.focus(),
			...(id ? { Escape: () => show(''), ' ': resize, r: () => sitemap.shown && repeat(sitemap.shown.example) } : {})
		});
</script>

<svelte:window onkeydown={key} />

<div class="flex h-full flex-col">
	<header class="flex h-[52px] shrink-0 items-center gap-1 min-[1400px]:gap-2 border-b pr-3 pl-4 whitespace-nowrap">
		<h1 class="mr-2 text-sm font-semibold">Sitemap</h1>
		{#each questions as q (q.left)}
			<button
				class={['text-muted-foreground hover:text-foreground flex h-8 items-center gap-1.5 rounded-lg px-1.5 min-[1400px]:px-2.5', sitemap.asked.left === q.left && 'bg-muted text-foreground']}
				aria-pressed={sitemap.asked.left === q.left}
				onclick={() => sitemap.set({ left: q.left })}>{q.name}{#if q.count !== undefined}<span class="text-muted-foreground">{q.count}</span>{/if}</button
			>
		{/each}
		<span class="ml-auto"></span>
		{#if history.hosts.length > 1 || sitemap.asked.host}
			<Select.Root type="single" value={sitemap.asked.host} onValueChange={(host) => sitemap.set({ host })}>
				<Select.Trigger aria-label="Host">{sitemap.asked.host || 'All hosts'}</Select.Trigger>
				<Select.Content>{#each ['', ...history.hosts] as host (host)}<Select.Item value={host} label={host || 'All hosts'} />{/each}</Select.Content>
			</Select.Root>
		{/if}
		<Select.Root type="single" value={sitemap.asked.as} onValueChange={(as) => sitemap.set({ as })}>
			<Select.Trigger aria-label="Tried as">{'As ' + (sitemap.asked.as || 'anyone')}</Select.Trigger>
			<Select.Content>{#each ['', ...history.identities.map((i) => i.name), 'anonymous'] as as (as)}<Select.Item value={as} label={as || 'Anyone'} />{/each}</Select.Content>
		</Select.Root>
		<InputGroup.Root class="w-56 min-w-28 min-[1400px]:w-72">
			<InputGroup.Input bind:ref={field} bind:value={text} oninput={typed} placeholder="Part of a path" aria-label="Part of a path" spellcheck={false} />
			<InputGroup.Addon><SearchIcon /></InputGroup.Addon>
		</InputGroup.Root>
	</header>
	<Resizable.PaneGroup direction="vertical" autoSaveId="voight-sitemap" storage={sizes} class="min-h-0 flex-1">
		<Resizable.Pane bind:this={list} order={1} defaultSize={55} minSize={15} collapsible collapsedSize={0}><RouteList chosen={at} {show} {repeat} /></Resizable.Pane>
		{#if id}
			<Resizable.Handle class="bg-input" />
			<Resizable.Pane order={2} defaultSize={45} minSize={20}><RoutePanel {id} {wide} {show} {resize} {repeat} {exchanges} /></Resizable.Pane>
		{/if}
	</Resizable.PaneGroup>
</div>
