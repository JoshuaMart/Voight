<script lang="ts">
	import Maximize from '@lucide/svelte/icons/maximize-2';
	import Minimize from '@lucide/svelte/icons/minimize-2';
	import X from '@lucide/svelte/icons/x';
	import { goto } from '$app/navigation';
	import { Button, buttonVariants } from '#lib/components/ui/button/index.js';
	import * as Menu from '#lib/components/ui/dropdown-menu/index.js';
	import ActorMark from './ActorMark.svelte';
	import StatusText from './StatusText.svelte';
	import { accountsOf } from '#lib/draft.js';
	import { actor } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import { countsOf } from '#lib/sequence.js';
	import { sitemap } from '#lib/sitemap.svelte.js';
	import { mergeable, nameOf } from '#lib/sitemap.js';

	let {
		id,
		wide,
		show,
		resize,
		repeat,
		exchanges
	}: { id: string; wide: boolean; show: (id: string) => void; resize: () => void; repeat: (id: string, as?: string) => void; exchanges: () => void } = $props();

	const r = $derived(sitemap.shown);
	const others = $derived(r ? mergeable(r, sitemap.routes).slice(0, 12) : []);
	const values = $derived(r?.parameters.some((p) => p.part === 'path') ?? false);
	const accounts = $derived(r ? [...accountsOf(history.identities, r.host), 'anonymous'] : []);

	let problem = $state('');
	$effect(() => {
		if (id) problem = '';
	});
	const correct = async (change: Parameters<typeof sitemap.correct>[0]) => (problem = await sitemap.correct(change));

	const table = 'grid items-center gap-x-3';
	const across = $derived(`grid-template-columns: 48px minmax(140px, 1fr) repeat(${accounts.length + 1}, 72px)`);
	const heading = 'text-muted-foreground mb-1.5 text-xs';
	const times = (n: number, what: string) => `${n} ${what}${n === 1 ? '' : 's'}`;
</script>

<div class="bg-card flex h-full min-h-0 flex-col">
	<div class="flex h-11 shrink-0 items-center gap-1 border-b pr-2 pl-4 whitespace-nowrap">
		{#if r}
			<span class="mr-3 truncate font-mono text-xs" title={r.path}><span class="text-muted-foreground">{r.method}</span>&ensp;{r.path}</span>
			{#if r.corrected}<span class="text-muted-foreground mr-2">corrected</span>{/if}
			{#if r.probed}<span class="text-muted-foreground mr-2" title="Only tries made it up, and every answer was a 404 or a 405">nothing there</span>{/if}
		{/if}
		<span class="ml-auto"></span>
		{#if r}
			<Menu.Root>
				<Menu.Trigger class={buttonVariants({ variant: 'ghost' })}>Correct</Menu.Trigger>
				<Menu.Content align="end" class="w-96">
					<Menu.Item disabled={!values} onSelect={() => correct({ split: id })}>Take the path of {id} out</Menu.Item>
					<Menu.Item disabled={!values} onSelect={() => correct({ split: id, all: true })}>Give each path its own route</Menu.Item>
					<Menu.Item disabled={!r.corrected} onSelect={() => correct({ undo: id })}>Undo the correction</Menu.Item>
					{#if others.length > 0}
						<Menu.Separator />
						<Menu.Group>
							<Menu.GroupHeading>Merge with</Menu.GroupHeading>
							{#each others as o (o.path)}<Menu.Item onSelect={() => correct({ merge: [id, o.example] })}><span class="truncate font-mono text-xs">{o.path}</span></Menu.Item>{/each}
						</Menu.Group>
					{/if}
				</Menu.Content>
			</Menu.Root>
			<Button variant="ghost" onclick={exchanges}>View {times(r.exchanges, 'exchange')}</Button>
			<Button onclick={() => repeat(r.example)} title="r" class="mx-1">Open in Repeater</Button>
		{/if}
		<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={resize} aria-label={wide ? 'Shrink' : 'Expand'} title="Space">{#if wide}<Minimize />{:else}<Maximize />{/if}</Button>
		<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={() => show('')} aria-label="Close" title="Esc"><X /></Button>
	</div>
	{#if problem}<p class="text-wait border-b px-4 py-2">{problem}</p>{/if}
	{#if sitemap.missing}
		<p class="text-muted-foreground p-4">{sitemap.missing}</p>
	{:else if r}
		<div class="grid min-h-0 flex-1 grid-cols-[minmax(0,1.5fr)_minmax(0,1fr)]">
			<section class="overflow-auto px-4 py-3">
				{#if r.parameters.length === 0}<p class="text-muted-foreground">No parameter was seen on this route.</p>
				{:else}
					<div class={[table, 'text-muted-foreground h-7 text-xs']} style={across}>
						<span></span><span>Parameter</span><span class="text-right">Tried</span>{#each accounts as name (name)}<span class="truncate text-right" title="Tried as {name}">{name}</span>{/each}
					</div>
					{#each r.parameters as p, i (i)}
						<div class={[table, 'h-7 border-t border-border/60']} style={across}>
							<span class="text-muted-foreground">{p.part}</span>
							<span class="truncate font-mono text-xs" title={p.name}>{nameOf(p)}{#if p.added}<span class="text-muted-foreground font-sans">&ensp;only in replays</span>{/if}</span>
							<span class={['text-right', p.tried ? 'text-muted-foreground' : '']}>{p.tried || (r.probed ? '' : 'not tried')}</span>
							{#each accounts as name (name)}<span class="text-muted-foreground text-right">{p.as?.[name] ?? '\u00b7'}</span>{/each}
						</div>
					{/each}
					{#if r.parameter_count > r.parameters.length}<p class="text-muted-foreground pt-2">{r.parameter_count - r.parameters.length} more are not listed.</p>{/if}
				{/if}
			</section>
			<section class="space-y-4 overflow-auto border-l px-4 py-3">
				<div>
					<h3 class={heading}>Called by</h3>
					{#each r.called as who (who.as)}<p class="flex h-6 items-center gap-2"><span>{who.as}</span><span class="text-muted-foreground truncate">{countsOf(who.statuses)}</span></p>{/each}
					{#each r.not_called ?? [] as name (name)}
						<p class="flex h-6 items-center gap-2"><span class="text-muted-foreground">{name}</span><span class="text-muted-foreground">never</span><button class="hover:underline" onclick={() => repeat(r.example, name)}>Replay {r.example} as {name}</button></p>
					{/each}
				</div>
				<div>
					<h3 class={heading}>Replays</h3>
					{#each r.replayed ?? [] as by (by.actor)}
						<p class="flex gap-2 leading-6"><span class="flex h-6 items-center"><ActorMark actor={by.actor} /></span><span class="min-w-0">{actor(by.actor)} <span class="text-muted-foreground">{by.count}</span>{#each by.changed ?? [] as c, i (i)}<span class="ml-2.5"><span class="font-mono text-xs">{c.name || c.part}</span>{#if c.part === 'header' || c.part === 'cookie'}&nbsp;<span class="text-muted-foreground">{c.part}</span>{/if}{#if c.count > 1}&nbsp;<span class="text-muted-foreground">{c.count}</span>{/if}</span>{/each}{#if by.same}<span class="text-muted-foreground ml-2.5">{by.same} with no other value</span>{/if}</span></p>
					{:else}<p class="text-muted-foreground">None yet.</p>{/each}
					{#each r.written ?? [] as by (by.actor)}<p class="text-muted-foreground leading-6">{actor(by.actor)} also wrote {times(by.count, 'request')}, which count as no try.</p>{/each}
				</div>
				<div>
					<h3 class={heading}>Example</h3>
					{#if r.exchange}
						<button class="flex max-w-full items-center gap-2 leading-6 hover:underline" onclick={() => (history.select(r.example), goto('/'))}><span class="text-muted-foreground">{r.example}</span><span class="truncate font-mono text-xs">{r.exchange.path}</span><StatusText exchange={r.exchange} /></button>
					{/if}
					{#if r.formats || r.types}<p class="text-muted-foreground truncate leading-6">{[r.formats && 'sends ' + r.formats.join(', '), r.types && 'answers ' + r.types.join(', ')].filter(Boolean).join('; ')}</p>{/if}
					{#if r.methods}<p class="leading-6"><span class="text-muted-foreground">Also seen:</span>{#each r.methods as m (m.method)}<button class="ml-2 font-mono text-xs hover:underline" onclick={() => show(m.example)} title={m.probed ? 'Only tries, all answered 404 or 405' : undefined}><span class={[m.probed && 'text-muted-foreground']}>{m.method}</span></button>{/each}</p>{/if}
				</div>
			</section>
		</div>
	{/if}
</div>
