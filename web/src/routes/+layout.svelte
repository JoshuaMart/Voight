<script lang="ts">
	import '../app.css';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import Diamond from '@lucide/svelte/icons/diamond';
	import List from '@lucide/svelte/icons/list';
	import Network from '@lucide/svelte/icons/network';
	import Hand from '@lucide/svelte/icons/hand';
	import Repeat from '@lucide/svelte/icons/repeat-2';
	import Timeline from '@lucide/svelte/icons/chart-gantt';
	import Settings from '@lucide/svelte/icons/settings-2';
	import Search from '@lucide/svelte/icons/search';
	import { onMount, untrack } from 'svelte';
	import Palette from '#lib/components/Palette.svelte';
	import { activity } from '#lib/activity.svelte.js';
	import { actor, span } from '#lib/format.js';
	import { held } from '#lib/held.svelte.js';
	import { history } from '#lib/history.svelte.js';
	import { repeater } from '#lib/repeater.svelte.js';
	import type { LayoutProps } from './$types';

	let { children }: LayoutProps = $props();

	let searching = $state(false);
	let now = $state(Date.now());

	onMount(() => {
		const over = new AbortController();
		history.follow(over.signal);
		held.follow(over.signal);
		const tick = setInterval(() => (now = Date.now()), 1000);
		return () => (over.abort(), clearInterval(tick));
	});

	$effect(() => {
		if (history.project) untrack(() => activity.reset());
	});

	$effect(() => {
		if (history.version) untrack(() => activity.refresh());
	});

	// Those whose calls are here, and those who sent something before calls were kept.
	const agents = $derived([...new Set([...activity.agents.map((a) => a.name), ...history.agents.map(actor)])].sort());
	const doing = (name: string) => {
		const agent = activity.agents.find((a) => a.name === name);
		return agent?.running?.[0]?.name ?? (agent ? span(now - Date.parse(agent.last)) : '');
	};

	$effect(() => {
		if (history.project) repeater.load(history.project);
	});

	const show = (id: string) => {
		history.select(id);
		goto('/');
	};

	const screens = [
		{ path: '/', name: 'History', icon: List },
		{ path: '/held', name: 'Held', icon: Hand },
		{ path: '/repeater', name: 'Repeater', icon: Repeat },
		{ path: '/sequences', name: 'Sequences', icon: Timeline },
		{ path: '/sitemap', name: 'Sitemap', icon: Network }
	];

	function key(event: KeyboardEvent) {
		if ((event.metaKey || event.ctrlKey) && event.key === 'k') {
			event.preventDefault();
			searching = !searching;
		}
	}

	const entry = 'hover:bg-muted/50 flex h-8 w-full items-center gap-2.5 rounded-lg px-2.5 text-left';
</script>

<svelte:head><title>{held.waiting.length > 0 ? held.waiting.length + ' held, ' : ''}{history.project ? history.project + ', Voight' : 'Voight'}</title></svelte:head>
<svelte:window onkeydown={key} />

{#if history.trouble === 'refused'}
	<main class="grid h-full place-content-center gap-2 text-center">
		<h1 class="text-base font-semibold">This browser has no access to Voight yet</h1>
		<p class="text-muted-foreground">Run <code class="text-foreground font-mono text-xs">voight ui</code> in a terminal: it opens this page with your token.</p>
	</main>
{:else}
	<div class="grid h-full min-w-[1100px] grid-cols-[220px_minmax(0,1fr)]">
		<aside class="flex flex-col gap-0.5 px-2 py-3">
			<button class="px-2.5 pb-2.5 text-left leading-normal" onclick={() => (searching = true)} title="Change project">
				<b class="block truncate text-sm font-semibold">{history.project || 'Voight'}</b>
				<span class="text-muted-foreground block truncate text-xs">{history.scope}</span>
			</button>
			<button class={[entry, 'text-muted-foreground border']} onclick={() => (searching = true)}><Search class="size-4" />Search<kbd class="ml-auto rounded border px-1 font-sans text-[11px]">⌘K</kbd></button>
			<h2 class="text-muted-foreground px-2.5 pt-4 pb-1.5 text-xs">Traffic</h2>
			{#each screens as s (s.path)}
				{const here = $derived(page.url.pathname === s.path || page.url.pathname.startsWith(s.path + '/'))}
				<a href={s.path} class={[entry, here && 'bg-muted hover:bg-muted']} aria-current={here ? 'page' : undefined}><s.icon class="size-4" />{s.name}{#if s.path === '/repeater' && repeater.tabs.length > 0}<span class="text-muted-foreground ml-auto">{repeater.tabs.length}</span>{:else if s.path === '/held' && held.first}<span class="text-wait ml-auto tabular-nums">{held.waiting.length > 1 ? held.waiting.length + ' held, ' : ''}{Math.ceil(Math.min(held.first.wait, Math.max(0, held.first.until - now)) / 1000)} s</span>{:else if s.path === '/held' && held.on}<span class="text-muted-foreground ml-auto">on</span>{/if}</a>
			{/each}
			<h2 class="text-muted-foreground px-2.5 pt-4 pb-1.5 text-xs">Agents</h2>
			{#each agents as name (name)}
				{const path = $derived('/agent/' + name)}
				{const here = $derived(page.url.pathname === path)}
				<a href={path} class={[entry, here && 'bg-muted hover:bg-muted']} aria-current={here ? 'page' : undefined}><Diamond class="size-4 shrink-0" /><span class="truncate">{name}</span><span class="text-muted-foreground ml-auto shrink-0">{doing(name)}</span></a>
			{:else}
				{const here = $derived(page.url.pathname === '/agent')}
				<a href="/agent" class={[entry, 'text-muted-foreground', here && 'bg-muted hover:bg-muted']} aria-current={here ? 'page' : undefined}><Diamond class="size-4" />Connect an agent</a>
			{/each}
			<h2 class="text-muted-foreground px-2.5 pt-4 pb-1.5 text-xs">Project</h2>
			<a href="/settings" class={[entry, page.url.pathname === '/settings' && 'bg-muted hover:bg-muted']} aria-current={page.url.pathname === '/settings' ? 'page' : undefined}><Settings class="size-4" />Settings</a>
			{#if history.trouble === 'silent'}<p class="text-fail mt-auto px-2.5">Voight does not answer. Start it with “voight serve”.</p>{/if}
		</aside>
		<main class="bg-card my-2 mr-2 min-h-0 overflow-hidden rounded-[10px] border">{@render children()}</main>
	</div>
	<Palette bind:open={searching} {show} />
{/if}
