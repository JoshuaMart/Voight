<script lang="ts">
	import { goto } from '$app/navigation';
	import * as ContextMenu from '#lib/components/ui/context-menu/index.js';
	import ChevronRight from '@lucide/svelte/icons/chevron-right';
	import ActorMark from './ActorMark.svelte';
	import Changed from './Changed.svelte';
	import StatusText from './StatusText.svelte';
	import { accountsOf } from '#lib/draft.js';
	import { actor, date, reads, size, time, url } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import { project } from '#lib/project.svelte.js';
	import { countsOf } from '#lib/sequence.js';
	import type { Exchange } from '#lib/types.js';

	let { show, repeat }: { show: (id: string, tab?: string) => void; repeat: (id: string, as?: string) => void } = $props();

	// The rows have one height, so that only those in view exist.
	const height = 32;
	const margin = 10;

	let list = $state<HTMLElement>();
	let top = $state(0);
	let room = $state(0);
	let pointed = $state.raw<Exchange>();

	const first = $derived(Math.max(0, Math.floor(top / height) - margin));
	const last = $derived(Math.min(history.rows.length, Math.ceil((top + room) / height) + margin));

	// What arrives at the top does not move what is being read.
	let anchor: string | undefined;
	$effect.pre(() => {
		const rows = history.rows;
		if (list && anchor && list.scrollTop > 0) {
			const at = rows.findIndex((r) => r.key === anchor);
			const was = Math.floor(list.scrollTop / height);
			if (at > was) {
				const to = list.scrollTop + (at - was) * height;
				queueMicrotask(() => list?.scrollTo({ top: to }));
			}
		}
	});

	function scrolled() {
		if (!list) return;
		top = list.scrollTop;
		anchor = history.rows[Math.floor(top / height)]?.key;
		if (list.scrollHeight - top - room < 40 * height) history.older();
	}

	// The row chosen with the keyboard, or from elsewhere, comes into view.
	$effect(() => {
		const at = history.rows.findIndex((r) => r.key === history.selected);
		if (at < 0 || !list || !room) return;
		const [from, to] = [at * height, (at + 1) * height];
		if (from < list.scrollTop) list.scrollTo({ top: from });
		else if (to > list.scrollTop + room - height) list.scrollTo({ top: to - room + height });
	});

	const statuses = (all: Exchange[]) => {
		const counts: Record<string, number> = {};
		for (const { status = 0 } of all) counts[status] = (counts[status] ?? 0) + 1;
		return countsOf(counts);
	};

	const columns =
		'grid grid-cols-[48px_92px_52px_minmax(0,1fr)_152px_100px_70px_62px_64px] min-[1400px]:grid-cols-[52px_104px_56px_minmax(0,1fr)_minmax(0,24%)_144px_78px_68px_68px] gap-x-2 items-center px-4';
</script>

{#snippet line(e: Exchange, inside: boolean)}
	<span class={['text-muted-foreground', inside && 'pl-3']}>{e.id}</span>
	<span class="flex items-center gap-2 truncate"><ActorMark actor={e.actor} />{actor(e.actor)}</span>
	<span class={['truncate font-mono text-xs', reads(e.method) && 'text-muted-foreground']}>{e.method}</span>
	<span class="truncate font-mono text-xs" title={url(e)}>
		{#if history.hosts.length > 1}<span class="text-muted-foreground">{e.host}</span>{/if}{e.path}
	</span>
	<span class="truncate">
		{#if e.base}<span class="text-muted-foreground mr-2">{e.base}</span><Changed exchange={e} />{/if}
	</span>
	<span class="flex items-center gap-2 overflow-hidden">
		{#if e.callbacks}<span class="text-back font-medium">{Object.keys(e.callbacks).join(' + ').toUpperCase()}</span>{/if}
		{#each e.tags ?? [] as tag (tag)}<span class="bg-input truncate px-1.5 py-px text-xs">{tag}</span>{/each}
		{#if e.rules}<span class="text-muted-foreground" title={e.rules.join('\n')}>rule</span>{/if}
	</span>
	<StatusText exchange={e} />
	<span class="text-muted-foreground text-right">{e.status ? size(e.response_size) : ''}</span>
	<span class="text-muted-foreground text-right" title={date(e.at)}>{time(e.at)}</span>
{/snippet}

<div class="flex h-full min-h-0 flex-col">
	<div class={[columns, 'text-muted-foreground bg-background h-8 shrink-0 border-b text-xs']}>
		<span>Id</span><span>Author</span><span>Method</span><span>Path</span><span>Replay of</span><span>Signals</span><span>Status</span><span class="text-right">Size</span><span class="text-right">Time</span>
	</div>
	{#if history.error && history.rows.length > 0}<p class="text-fail shrink-0 border-b px-4 py-2">{history.error}</p>{/if}
	<ContextMenu.Root>
		<ContextMenu.Trigger class="min-h-0 flex-1">
			<div bind:this={list} bind:clientHeight={room} onscroll={scrolled} class="h-full overflow-y-auto" role="tree" aria-label="Exchanges" tabindex="-1">
				{#if history.rows.length === 0 && history.loaded}
					<p class="text-muted-foreground px-4 py-3">
						{#if history.error}{history.error}{:else if Object.values(history.filter).some(Boolean)}No exchange matches.{:else}Nothing recorded yet. Point a browser at the proxy, or send a request with “voight send”.{/if}
					</p>
				{/if}
				<div class="relative" style:height="{history.rows.length * height}px">
					<div class="absolute inset-x-0" style:top="{first * height}px">
						{#each history.rows.slice(first, last) as row (row.key)}
							{#if row.kind === 'exchange'}
								{const chosen = $derived(row.key === history.selected)}
								<button
									role="treeitem"
									data-row
									aria-selected={chosen}
									aria-level={row.inside ? 2 : 1}
									data-id={row.key}
									tabindex="-1"
									class={[columns, 'h-8 w-full border-b border-border/60 text-left outline-none', chosen ? 'chosen' : 'hover:bg-muted/50']}
									onclick={() => (chosen ? show('') : show(row.key))}
									oncontextmenu={() => (pointed = row.exchange)}
								>
									{@render line(row.exchange, row.inside)}
								</button>
							{:else}
								{const e = $derived(row.exchanges[0])}
								<button
									role="treeitem"
									data-row
									aria-selected="false"
									aria-expanded={row.open}
									aria-level={1}
									tabindex="-1"
									class={[columns, 'hover:bg-muted/50 h-8 w-full border-b border-border/60 text-left outline-none']}
									onclick={() => history.fold(row.key)}
									oncontextmenu={() => (pointed = e)}
								>
									<span class="text-muted-foreground">{row.key}</span>
									<span class="flex items-center gap-2 truncate"><ActorMark actor={e.actor} />{actor(e.actor)}</span>
									<span class={['truncate font-mono text-xs', reads(e.method) && 'text-muted-foreground']}>{e.method}</span>
									<span class="truncate font-mono text-xs">{#if history.hosts.length > 1}<span class="text-muted-foreground">{e.host}</span>{/if}{e.path}</span>
									<span class="text-muted-foreground flex min-w-0 items-center gap-1"><ChevronRight class={['size-3.5 shrink-0 transition-transform', row.open && 'rotate-90']} /><span class="truncate">{row.exchanges.length} requests in one sequence</span></span>
									<span></span>
									<span class="text-muted-foreground col-span-2 truncate">{statuses(row.exchanges)}</span>
									<span class="text-muted-foreground text-right">{time(e.at)}</span>
								</button>
							{/if}
						{/each}
					</div>
				</div>
			</div>
		</ContextMenu.Trigger>
		{#if pointed}
			{const e = $derived(pointed)}
			<ContextMenu.Content class="w-60">
				<ContextMenu.Item onSelect={() => show(e.id)}>Open {e.id}</ContextMenu.Item>
				<ContextMenu.Item onSelect={() => repeat(e.id)}>Open in Repeater<ContextMenu.Shortcut>r</ContextMenu.Shortcut></ContextMenu.Item>
				{#each accountsOf(project.identities, e.host) as name (name)}<ContextMenu.Item onSelect={() => repeat(e.id, name)}>Replay as {name}</ContextMenu.Item>{/each}
				<ContextMenu.Item onSelect={() => repeat(e.id, 'anonymous')}>Replay as anonymous</ContextMenu.Item>
				<ContextMenu.Item onSelect={() => goto('/settings?account=' + e.id)}>Save its account</ContextMenu.Item>
				{#if !e.not_sent || e.base || e.callbacks || e.sequence}<ContextMenu.Separator />{/if}
				{#if !e.not_sent}<ContextMenu.Item onSelect={() => goto('/sitemap/' + e.id)}>View its route</ContextMenu.Item>{/if}
				{#if e.sequence}<ContextMenu.Item onSelect={() => goto('/sequences/' + e.sequence)}>View its sequence {e.sequence}</ContextMenu.Item>{/if}
				{#if e.base}<ContextMenu.Item onSelect={() => show(e.base!)}>Go to the original {e.base}</ContextMenu.Item>{/if}
				{#if e.callbacks}<ContextMenu.Item onSelect={() => show(e.id, 'callbacks')}>View callbacks</ContextMenu.Item>{/if}
				<ContextMenu.Separator />
				<ContextMenu.Item onSelect={() => history.set({ host: e.host })}>Filter on {e.host}</ContextMenu.Item>
				<ContextMenu.Item onSelect={() => navigator.clipboard.writeText(url(e))}>Copy the URL</ContextMenu.Item>
			</ContextMenu.Content>
		{/if}
	</ContextMenu.Root>
</div>
