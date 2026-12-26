<script lang="ts">
	import { goto } from '$app/navigation';
	import SearchIcon from '@lucide/svelte/icons/search';
	import type { Pane } from 'paneforge';
	import ActorMark from '#lib/components/ActorMark.svelte';
	import ExchangeList from '#lib/components/ExchangeList.svelte';
	import ExchangePanel from '#lib/components/ExchangePanel.svelte';
	import * as InputGroup from '#lib/components/ui/input-group/index.js';
	import * as Resizable from '#lib/components/ui/resizable/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import { actor } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import { repeater } from '#lib/repeater.svelte.js';

	let tab = $state('content');
	let wide = $state(false);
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
			wide = false;
		}
	}

	/** Opens an exchange in the repeater, and sends it at once if it is as an account. */
	async function repeat(id: string, as = '') {
		const tab = await repeater.openID(id, as);
		await goto('/repeater');
		if (as) tab.send();
	}

	function resize() {
		wide = !wide;
		if (wide) list?.collapse();
		else list?.expand();
	}

	function key(event: KeyboardEvent) {
		const target = event.target as HTMLElement;
		if (event.metaKey || event.ctrlKey || event.altKey || document.querySelector('[role=dialog], [role=menu]')) return;
		if (/^(INPUT|TEXTAREA)$/.test(target.tagName)) {
			if (event.key === 'Escape') target.blur();
			return;
		}
		if (target.closest('[role=tablist], [role=listbox][data-slot], [role=separator]')) return;
		if (event.key === ' ' && target.closest('button:not([role=treeitem])')) return;
		const actions: Record<string, () => void> = {
			ArrowDown: () => history.step(1),
			ArrowUp: () => history.step(-1),
			'/': () => field?.focus(),
			...(history.selected ? { Escape: () => show(''), ' ': resize, r: () => repeat(history.selected) } : {})
		};
		const action = actions[event.key];
		if (action) {
			event.preventDefault();
			action();
		}
	}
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
		<span class="ml-auto"></span>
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
	<Resizable.PaneGroup direction="vertical" autoSaveId="voight-history" class="min-h-0 flex-1">
		<Resizable.Pane bind:this={list} order={1} defaultSize={48} minSize={15} collapsible collapsedSize={0}><ExchangeList {show} {repeat} /></Resizable.Pane>
		{#if history.selected}
			<Resizable.Handle class="bg-input" />
			<Resizable.Pane order={2} defaultSize={52} minSize={20}><ExchangePanel id={history.selected} bind:tab {wide} {show} {resize} {repeat} /></Resizable.Pane>
		{/if}
	</Resizable.PaneGroup>
</div>
