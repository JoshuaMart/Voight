<script lang="ts">
	import * as Command from '#lib/components/ui/command/index.js';
	import ActorMark from './ActorMark.svelte';
	import StatusText from './StatusText.svelte';
	import { activity } from '#lib/activity.svelte.js';
	import { call } from '#lib/api.js';
	import { goto } from '$app/navigation';
	import { held } from '#lib/held.svelte.js';
	import { history, none } from '#lib/history.svelte.js';
	import { repeater } from '#lib/repeater.svelte.js';
	import { sitemap } from '#lib/sitemap.svelte.js';
	import type { Exchange, Project, Reading, SearchResult } from '#lib/types.js';

	let { open = $bindable(), show }: { open: boolean; show: (id: string) => void } = $props();

	let text = $state('');
	let found = $state.raw<Exchange[]>([]);
	let projects = $state.raw<Project[]>([]);
	let error = $state('');

	$effect(() => {
		if (!open) return;
		text = '';
		error = '';
		call<Project[]>('projects').then((all) => (projects = all), () => {});
	});

	$effect(() => {
		const asked = text.trim();
		const over = new AbortController();
		const wait = setTimeout(async () => {
			try {
				if (/^e\d+$/.test(asked)) found = [(await call<Reading>('read', { id: asked, view: 'head' }, over.signal)).exchange];
				else found = asked ? (await call<SearchResult>('search', { text: asked, limit: 12 }, over.signal)).exchanges : [];
			} catch {
				if (!over.signal.aborted) found = [];
			}
		}, 200);
		return () => (clearTimeout(wait), over.abort());
	});

	const has = (name: string) => name.toLowerCase().includes(text.trim().toLowerCase());
	const requests = $derived([
		...(/^e\d+$/.test(text.trim()) && found[0] ? [{ name: `Open ${found[0].id} in Repeater`, run: () => repeater.open(found[0]) }] : []),
		...(has('new request') ? [{ name: 'New request', run: () => repeater.blank() }] : [])
	]);
	const filters = [
		{ name: 'Show what called back', set: { status: 'callback' } },
		{ name: 'Show what was not sent', set: { status: 'not-sent' } },
		{ name: 'Show all', set: none }
	];
	const routes = [
		{ name: 'Show the routes never replayed', left: 'route' },
		{ name: 'Show the parameters never tried', left: 'parameter' }
	];
	const sequence = $derived(/^s\d+$/.test(text.trim()) ? text.trim() : '');
	const hold = $derived(held.on ? { name: 'Stop holding requests', run: () => held.stop() } : { name: 'Hold the requests of the browser', run: () => void held.start() });
	const agents = $derived(activity.agents.filter((a) => has('show what ' + a.name + ' does')));
	const others = $derived(projects.filter((p) => !p.open && has('open the project ' + p.name)));

	function run(action: () => void) {
		open = false;
		action();
	}

	async function change(name: string) {
		try {
			await call('projects/open', { name });
			open = false;
		} catch (e) {
			error = (e as Error).message;
		}
	}
</script>

<!-- The daemon searches the exchanges, so the list is not filtered again. -->
<Command.Dialog bind:open shouldFilter={false} title="Search" description="An exchange, a text, or an action" class="top-[13vh]! sm:max-w-[640px]">
	<Command.Input bind:value={text} placeholder="An exchange, a text, an action" />
	<Command.List class="max-h-96">
		{#if error}<p class="text-wait px-3 py-2">{error}</p>{/if}
		{#if found.length > 0}
			<Command.Group heading="Exchanges">
				{#each found as e (e.id)}
					<Command.Item value={e.id} onSelect={() => run(() => show(e.id))}>
						<ActorMark actor={e.actor} /><span class="text-muted-foreground">{e.id}</span>
						<span class="truncate font-mono text-xs">{e.method} {e.path}</span><Command.Shortcut class="tracking-normal"><StatusText exchange={e} /></Command.Shortcut>
					</Command.Item>
				{/each}
			</Command.Group>
		{/if}
		{#if sequence}
			<Command.Group heading="Sequences"><Command.Item value={sequence} onSelect={() => run(() => goto('/sequences/' + sequence))}>Open the sequence {sequence}</Command.Item></Command.Group>
		{/if}
		{#if requests.length > 0}
			<Command.Group heading="Repeater">
				{#each requests as r (r.name)}<Command.Item value={r.name} onSelect={() => run(() => (r.run(), goto('/repeater')))}>{r.name}</Command.Item>{/each}
			</Command.Group>
		{/if}
		{#if filters.some((f) => has(f.name))}
			<Command.Group heading="History">
				{#each filters.filter((f) => has(f.name)) as f (f.name)}<Command.Item value={f.name} onSelect={() => run(() => (history.set(f.set), goto('/')))}>{f.name}</Command.Item>{/each}
			</Command.Group>
		{/if}
		{#if routes.some((r) => has(r.name))}
			<Command.Group heading="Sitemap">
				{#each routes.filter((r) => has(r.name)) as r (r.name)}<Command.Item value={r.name} onSelect={() => run(() => (sitemap.set({ left: r.left }), goto('/sitemap')))}>{r.name}</Command.Item>{/each}
			</Command.Group>
		{/if}
		{#if has(hold.name)}
			<Command.Group heading="Held"><Command.Item value={hold.name} onSelect={() => run(() => (hold.run(), goto('/held')))}>{hold.name}</Command.Item></Command.Group>
		{/if}
		{#if agents.length > 0}
			<Command.Group heading="Agents">
				{#each agents as a (a.name)}<Command.Item value={'agent ' + a.name} onSelect={() => run(() => goto('/agent/' + a.name))}>Show what {a.name} does</Command.Item>{/each}
			</Command.Group>
		{/if}
		{#if has('settings')}
			<Command.Group heading="Project"><Command.Item value="settings" onSelect={() => run(() => goto('/settings'))}>Settings</Command.Item></Command.Group>
		{/if}
		{#if others.length > 0}
			<Command.Group heading="Projects">
				{#each others as p (p.name)}<Command.Item value={'project ' + p.name} onSelect={() => change(p.name)}>Open the project {p.name}</Command.Item>{/each}
			</Command.Group>
		{/if}
	</Command.List>
</Command.Dialog>
