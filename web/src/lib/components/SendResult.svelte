<script lang="ts">
	import * as Select from '#lib/components/ui/select/index.js';
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import Accounts from './Accounts.svelte';
	import Beside from './Beside.svelte';
	import Response from './Response.svelte';
	import Side from './Side.svelte';
	import { Shown } from '#lib/exchange.svelte.js';
	import { repeater, type Tab } from '#lib/repeater.svelte.js';

	let { tab, on = $bindable() }: { tab: Tab; on: string } = $props();

	const shown = new Shown(() => tab.shown);
	let raw = $state(false);

	const reading = $derived(shown.reading?.exchange.id === tab.shown ? shown.reading : undefined);
	const sent = $derived(tab.sends.includes(tab.shown));
	const said = $derived(tab.said[tab.shown]);
	const tabs = $derived([
		...(tab.accounts.length > 0 ? [{ key: 'accounts', name: 'Accounts', count: 0 }] : []),
		{ key: 'response', name: 'Response', count: 0 },
		...(sent ? [{ key: 'request', name: 'Sent', count: 0 }] : []),
		...(reading ? shown.tabs : [])
	]);
	const current = $derived(tabs.some((t) => t.key === on) ? on : 'response');
	const past = $derived([...new Set([...tab.sends, ...(tab.from ? [tab.from] : [])])]);
	const label = (id: string) => (id === tab.from && !tab.sends.includes(id) ? id + ', original' : id);

	function choose(id: string) {
		tab.shown = id;
		if (current === 'accounts') on = 'response';
		repeater.save();
	}
</script>

<Tabs.Root value={current} onValueChange={(value) => (on = value)} class="h-full min-h-0 gap-0">
	<div class="flex h-11 shrink-0 items-center gap-1 border-b pr-2 pl-4">
		<Tabs.List variant="line" class="h-11! gap-4 p-0">
			{#each tabs as t (t.key)}
				<Tabs.Trigger value={t.key} class="h-11 flex-none px-0 font-normal after:bottom-0! dark:border-0">{t.name}{#if t.count}<span class="text-muted-foreground">{t.count}</span>{/if}</Tabs.Trigger>
			{/each}
		</Tabs.List>
		<span class="ml-auto"></span>
		{#if past.length > 0}
			<Select.Root type="single" value={tab.shown} onValueChange={choose}>
				<Select.Trigger aria-label="Send shown" class="border-transparent dark:bg-transparent">{label(tab.shown)}</Select.Trigger>
				<Select.Content align="end">{#each past as id (id)}<Select.Item value={id} label={label(id)} />{/each}</Select.Content>
			</Select.Root>
		{/if}
	</div>
	<Tabs.Content value={current} class={['min-h-0 flex-1 overflow-auto', current !== 'accounts' && 'px-4 py-3']}>
		{#if current === 'accounts'}
			<Accounts accounts={tab.accounts} original={tab.from} show={choose} />
		{:else if !tab.shown}
			<p class="text-muted-foreground">Not sent yet.</p>
		{:else if shown.error}
			<p class="text-muted-foreground">{shown.error}</p>
		{:else if reading}
			{#if current === 'response' || current === 'request'}
				<div class="text-muted-foreground mb-2 flex gap-3.5">
					<button class={['hover:text-foreground', !raw && 'text-foreground']} aria-pressed={!raw} onclick={() => (raw = false)}>Pretty</button>
					<button class={['hover:text-foreground', raw && 'text-foreground']} aria-pressed={raw} onclick={() => (raw = true)}>Raw</button>
					{#if said?.as}<span class="ml-auto truncate" title={[...(said.as.removed ?? []).map((n) => 'removed ' + n), ...(said.as.added ?? []).map((n) => 'added ' + n)].join('\n')}>sent as {said.as.name}</span>{/if}
				</div>
				{#if said?.as}
					{#if said.as.doubt}<p class="text-wait mb-2">{said.as.doubt}</p>{/if}
					{#if said.as.suspects}<p class="text-wait mb-2">Kept, and may identify the original account: {said.as.suspects.join(', ')}</p>{/if}
					{#if said.as.csrf}<p class="text-wait mb-2">Kept, and may explain a refusal: {said.as.csrf.join(', ')}</p>{/if}
					{#if said.as.unread}<p class="text-wait mb-2">{said.as.unread}</p>{/if}
				{/if}
				{#if current === 'response'}<Response {shown} {raw} />
				{:else}<Side id={tab.shown} side="request" read={shown.request} {raw} marks={shown.marks} />{/if}
			{:else}
				<Beside {reading} tab={current} />
			{/if}
		{/if}
	</Tabs.Content>
</Tabs.Root>
