<script lang="ts">
	import { page } from '$app/state';
	import Maximize from '@lucide/svelte/icons/maximize-2';
	import Minimize from '@lucide/svelte/icons/minimize-2';
	import X from '@lucide/svelte/icons/x';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import ActorMark from './ActorMark.svelte';
	import Beside from './Beside.svelte';
	import Response from './Response.svelte';
	import Side from './Side.svelte';
	import { Shown } from '#lib/exchange.svelte.js';
	import { history } from '#lib/history.svelte.js';

	let {
		id,
		tab = $bindable(),
		wide,
		show,
		resize,
		repeat
	}: { id: string; tab: string; wide: boolean; show: (id: string) => void; resize: () => void; repeat: (id: string) => void } = $props();

	const shown = new Shown(() => id);
	let raw = $state(false);

	const reading = $derived(shown.reading);
	const e = $derived(reading?.exchange);
	// A plain send is a sequence too, which says nothing more.
	const several = $derived(!!e?.sequence && page.route.id !== '/sequences/[[id]]' && history.exchanges.some((x) => x.sequence === e.sequence && x.id !== e.id));
	const tabs = $derived([{ key: 'content', name: 'Request and response', count: 0 }, ...shown.tabs]);
	const current = $derived(tabs.some((t) => t.key === tab) ? tab : 'content');
</script>

<Tabs.Root value={current} onValueChange={(value) => (tab = value)} class="bg-card h-full min-h-0 gap-0">
	<div class="flex h-11 shrink-0 items-center gap-1 border-b pr-2 pl-4">
		<span class="mr-3 flex items-center gap-2 font-semibold">{#if e}<ActorMark actor={e.actor} />{/if}{id}</span>
		<Tabs.List variant="line" class="h-11! gap-4 p-0">
			{#each tabs as t (t.key)}
				<Tabs.Trigger value={t.key} class="h-11 flex-none px-0 font-normal after:bottom-0! dark:border-0">{t.name}{#if t.count}<span class="text-muted-foreground">{t.count}</span>{/if}</Tabs.Trigger>
			{/each}
		</Tabs.List>
		<span class="ml-auto"></span>
		{#if several}<Button variant="ghost" href="/sequences/{e!.sequence}">View sequence</Button>{/if}
		{#if e?.base}<Button variant="ghost" onclick={() => show(e.base!)}>View original</Button>{/if}
		<Button onclick={() => repeat(id)} title="r" class="mx-1">Open in Repeater</Button>
		<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={resize} aria-label={wide ? 'Shrink' : 'Expand'} title="Space">{#if wide}<Minimize />{:else}<Maximize />{/if}</Button>
		<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={() => show('')} aria-label="Close" title="Esc"><X /></Button>
	</div>
	{#if shown.error}
		<p class="text-muted-foreground p-4">{shown.error}</p>
	{:else if reading && e}
		{#if current === 'content'}
			<Tabs.Content value="content" class="grid min-h-0 flex-1 grid-cols-2">
				<div class="overflow-auto px-4 py-3">
					<div class="text-muted-foreground mb-2 flex gap-3.5">
						<button class={['hover:text-foreground', !raw && 'text-foreground']} aria-pressed={!raw} onclick={() => (raw = false)}>Pretty</button>
						<button class={['hover:text-foreground', raw && 'text-foreground']} aria-pressed={raw} onclick={() => (raw = true)}>Raw</button>
						{#if reading.secrets}<span class="ml-auto truncate" title="Names replaced by their values">{reading.secrets.join(', ')}</span>{/if}
					</div>
					{#each e.rules as rule, i (i)}<p class="text-muted-foreground mb-2">{rule}</p>{/each}
					{#if reading.request}<Side id={e.id} side="request" read={shown.request} {raw} marks={shown.marks} />{:else}<p class="text-muted-foreground">No request was read here.</p>{/if}
				</div>
				<div class="overflow-auto border-l px-4 py-3"><Response {shown} {raw} /></div>
			</Tabs.Content>
		{:else}
			<Tabs.Content value={current} class="min-h-0 flex-1 overflow-auto px-4 py-3"><Beside {reading} tab={current} /></Tabs.Content>
		{/if}
	{/if}
</Tabs.Root>
