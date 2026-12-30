<script lang="ts">
	import * as ContextMenu from '#lib/components/ui/context-menu/index.js';
	import { origin, reads } from '#lib/format.js';
	import { countsOf } from '#lib/sequence.js';
	import { sitemap } from '#lib/sitemap.svelte.js';
	import { nameOf, split, statusesOf } from '#lib/sitemap.js';
	import type { Route } from '#lib/types.js';

	let { chosen, show, repeat }: { chosen: number; show: (id: string) => void; repeat: (id: string) => void } = $props();

	let list = $state<HTMLElement>();
	let room = $state(0);
	let pointed = $state.raw<Route>();

	function scrolled() {
		if (list && list.scrollHeight - list.scrollTop - room < 1200) sitemap.more();
	}

	$effect(() => {
		if (chosen >= 0 && room) list?.querySelector(`[data-at="${chosen}"]`)?.scrollIntoView({ block: 'nearest' });
	});

	const several = $derived(new Set(sitemap.routes.map(origin)).size > 1);
	const c = $derived(sitemap.coverage);
	const columns =
		'grid grid-cols-[52px_minmax(0,30%)_minmax(0,1fr)_52px_minmax(0,1fr)] min-[1400px]:grid-cols-[56px_minmax(0,31%)_minmax(0,1.1fr)_56px_minmax(0,1.1fr)] gap-x-4 items-center px-4';
</script>

{#snippet line(r: Route)}
	{const p = $derived(split(r))}
	<span class={['truncate font-mono text-xs', reads(r.method) && 'text-muted-foreground']}>{r.method}</span>
	<span class="truncate font-mono text-xs" title={origin(r) + r.path}>{r.path}</span>
	<span class="truncate">
		{#each r.called as who (who.as)}<span class="mr-3" title={countsOf(who.statuses)}>{who.as} <span class="text-muted-foreground">{statusesOf(who.statuses).join(' ')}</span></span>{/each}
		{#if r.empty}<span class="text-wait mr-3" title="A success without a body: some servers answer so for any path">empty</span>{/if}
		{#if r.not_called}<span class="text-muted-foreground">never {r.not_called.join(', ')}</span>{/if}
	</span>
	<span class={['text-right', !r.replays && 'text-muted-foreground']}>{r.replays || (r.probed ? '' : 'none')}</span>
	<!-- What is left stands out, and what was tried steps back. -->
	<span class="truncate font-mono text-xs">
		{#each p.left as x, i (i)}<span class={['mr-2.5', r.probed && 'text-muted-foreground']}>{nameOf(x)}</span>{/each}{#if p.moreLeft}<span class="mr-2.5 font-sans">+{p.moreLeft}</span>{/if}
		{#each p.tried as x, i (i)}<span class="text-muted-foreground mr-2.5 line-through">{nameOf(x)}</span>{/each}{#if p.moreTried}<span class="text-muted-foreground font-sans">+{p.moreTried} tried</span>{/if}
	</span>
{/snippet}

<div class="flex h-full min-h-0 flex-col">
	<div class={[columns, 'text-muted-foreground bg-background h-8 shrink-0 border-b text-xs']}>
		<span>Method</span><span>Route</span><span>Called by</span><span class="text-right">Replays</span><span class="truncate">Parameters{#if c}, {c.not_tried} of {c.parameters} not tried{/if}</span>
	</div>
	<ContextMenu.Root>
		<ContextMenu.Trigger class="min-h-0 flex-1">
			<div bind:this={list} bind:clientHeight={room} onscroll={scrolled} class="h-full overflow-y-auto" role="listbox" aria-label="Routes" tabindex="-1">
				{#if sitemap.error}<p class="text-muted-foreground px-4 py-3">{sitemap.error}</p>
				{:else if sitemap.loaded && sitemap.routes.length === 0}
					<p class="text-muted-foreground px-4 py-3">
						{#if sitemap.asked.left === 'probed'}Every path tried so far has something.{:else if sitemap.asked.left && c?.routes}Nothing left here.{:else if Object.values(sitemap.asked).some(Boolean)}No route matches.{:else if c?.static}Only styles, scripts, images and fonts so far.{:else}No route yet. They come from what goes through Voight: it does not crawl.{/if}
					</p>
				{/if}
				{#each sitemap.routes as r, i (r.scheme + r.host + r.port + r.method + r.path + r.example)}
					{#if several && (i === 0 || origin(sitemap.routes[i - 1]) !== origin(r))}<h2 class="text-muted-foreground border-b border-border/60 px-4 pt-3 pb-1.5 text-xs">{origin(r)}</h2>{/if}
					<button
						role="option"
						data-row
						data-at={i}
						aria-selected={i === chosen}
						tabindex="-1"
						class={[columns, 'h-8 w-full border-b border-border/60 text-left outline-none', i === chosen ? 'chosen' : 'hover:bg-muted/50']}
						onclick={() => show(i === chosen ? '' : r.example)}
						oncontextmenu={() => (pointed = r)}
					>
						{@render line(r)}
					</button>
				{/each}
				{#if sitemap.loaded && c?.static && !sitemap.asked.left}<p class="text-muted-foreground px-4 py-2">{c.static} {c.static === 1 ? 'style, script, image or font is' : 'styles, scripts, images and fonts are'} not listed. Type a part of the path to see them.</p>{/if}
				{#if sitemap.loaded && sitemap.notSent && !sitemap.asked.left}<p class="text-muted-foreground px-4 py-2">{sitemap.notSent} {sitemap.notSent === 1 ? 'request' : 'requests'} did not leave, and {sitemap.notSent === 1 ? 'counts' : 'count'} nowhere here.</p>{/if}
			</div>
		</ContextMenu.Trigger>
		{#if pointed}
			{const r = $derived(pointed)}
			<ContextMenu.Content class="w-60">
				<ContextMenu.Item onSelect={() => show(r.example)}>Open the route</ContextMenu.Item>
				<ContextMenu.Item onSelect={() => repeat(r.example)}>Open {r.example} in Repeater<ContextMenu.Shortcut>r</ContextMenu.Shortcut></ContextMenu.Item>
				<ContextMenu.Separator />
				<ContextMenu.Item onSelect={() => sitemap.set({ host: r.host })}>Filter on {r.host}</ContextMenu.Item>
				<ContextMenu.Item onSelect={() => navigator.clipboard.writeText(r.path)}>Copy the path</ContextMenu.Item>
			</ContextMenu.Content>
		{/if}
	</ContextMenu.Root>
</div>
