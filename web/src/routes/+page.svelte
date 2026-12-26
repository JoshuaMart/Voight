<script lang="ts">
	import SearchIcon from '@lucide/svelte/icons/search';
	import X from '@lucide/svelte/icons/x';
	import type { Pane } from 'paneforge';
	import ActorMark from '#lib/components/ActorMark.svelte';
	import ExchangeList from '#lib/components/ExchangeList.svelte';
	import ExchangePanel from '#lib/components/ExchangePanel.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as InputGroup from '#lib/components/ui/input-group/index.js';
	import * as Resizable from '#lib/components/ui/resizable/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import { keyed, repeat } from '#lib/actions.js';
	import { actor } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import { sizes } from '#lib/panes.js';

	let tab = $state('content');
	let text = $state('');
	let field = $state<HTMLInputElement | null>(null);
	let list = $state<Pane>();

	const authors = $derived(['', 'owner', 'proxy', ...history.agents]);
	const statuses = [
		['', 'All statuses'],
		['2xx', '2xx'],
		['3xx', '3xx'],
		['4xx', '4xx'],
		['5xx', '5xx'],
		['not-sent', 'Not sent'],
		['callback', 'Called back']
	];

	// The filter also changes from the palette, or with the project.
	$effect(() => {
		text = history.filter.text;
	});
	let wait: ReturnType<typeof setTimeout>;
	function typed() {
		clearTimeout(wait);
		const asked = text;
		wait = setTimeout(() => history.set({ text: asked }), 250);
	}

	function show(id: string, on = 'content') {
		if (on !== 'content') tab = on;
		if (id) history.select(id);
		else {
			history.selected = '';
			history.wide = false;
		}
	}

	history.wide = false; // the page opens with its list
	const resize = () => (history.wide = !history.wide);
	$effect(() => {
		if (history.wide) list?.collapse();
		else list?.expand();
	});

	const key = (event: KeyboardEvent) =>
		keyed(event, {
			ArrowDown: () => history.step(1),
			ArrowUp: () => history.step(-1),
			'/': () => field?.focus(),
			...(history.selected ? { Escape: () => show(''), ' ': resize, r: () => repeat(history.selected) } : {})
		});
</script>

<svelte:window onkeydown={key} />

<div class="flex h-full flex-col">
	<header class="flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4 whitespace-nowrap">
		<h1 class="mr-2 text-sm font-semibold">History</h1>
		{#each authors as name (name)}
			<button
				class={['text-muted-foreground hover:text-foreground flex h-8 items-center gap-1.5 rounded-lg px-2.5', history.filter.actor === name && 'bg-muted text-foreground']}
				aria-pressed={history.filter.actor === name}
				onclick={() => history.set({ actor: name })}>{#if name}<ActorMark actor={name} />{actor(name)}{:else}All{/if}</button
			>
		{/each}
		{#if history.recording?.failing}<span class="text-fail truncate" title={history.recording.failing}>Recording stopped: {history.recording.failing}</span>{/if}
		{#if history.unwritten.length > 0}<span class="text-wait truncate">{history.unwritten.join(', ')} not written yet</span>{/if}
		{#if history.filter.route}
			<span class="bg-muted flex h-8 items-center gap-1 rounded-lg pl-2.5"><a href="/sitemap/{history.filter.route}" class="hover:underline">Route of {history.filter.route}</a><Button variant="ghost" size="icon-sm" class="text-muted-foreground" onclick={() => history.set({ route: '' })} aria-label="Show all the routes"><X /></Button></span>
		{/if}
		<span class="ml-auto"></span>
		{#if history.identities.length > 0 || history.filter.as}
			<Select.Root type="single" value={history.filter.as} onValueChange={(as) => history.set({ as })}>
				<Select.Trigger aria-label="Account">{history.filter.as ? 'As ' + history.filter.as : 'All accounts'}</Select.Trigger>
				<Select.Content>{#each new Set(['', ...history.identities.map((i) => i.name), 'anonymous', 'undeclared']) as as (as)}<Select.Item value={as} label={as || 'All accounts'} />{/each}</Select.Content>
			</Select.Root>
		{/if}
		<Select.Root type="single" value={history.filter.host} onValueChange={(host) => history.set({ host })}>
			<Select.Trigger aria-label="Host">{history.filter.host || 'All hosts'}</Select.Trigger>
			<Select.Content>{#each ['', ...history.hosts] as host (host)}<Select.Item value={host} label={host || 'All hosts'} />{/each}</Select.Content>
		</Select.Root>
		<Select.Root type="single" value={history.filter.status} onValueChange={(status) => history.set({ status })}>
			<Select.Trigger aria-label="Status">{statuses.find(([value]) => value === history.filter.status)?.[1]}</Select.Trigger>
			<Select.Content>{#each statuses as [value, label] (value)}<Select.Item {value} {label} />{/each}</Select.Content>
		</Select.Root>
		<InputGroup.Root class="w-72">
			<InputGroup.Input bind:ref={field} bind:value={text} oninput={typed} placeholder="Search in the bytes" aria-label="Search in the bytes" spellcheck={false} />
			<InputGroup.Addon><SearchIcon /></InputGroup.Addon>
		</InputGroup.Root>
	</header>
	<Resizable.PaneGroup direction="vertical" autoSaveId="voight-history" storage={sizes} class="min-h-0 flex-1">
		<Resizable.Pane bind:this={list} order={1} defaultSize={48} minSize={15} collapsible collapsedSize={0}><ExchangeList {show} {repeat} /></Resizable.Pane>
		{#if history.selected}
			<Resizable.Handle class="bg-input" />
			<Resizable.Pane order={2} defaultSize={52} minSize={20}><ExchangePanel id={history.selected} bind:tab wide={history.wide} {show} {resize} {repeat} /></Resizable.Pane>
		{/if}
	</Resizable.PaneGroup>
</div>
