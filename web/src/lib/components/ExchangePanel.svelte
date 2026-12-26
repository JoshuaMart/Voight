<script lang="ts">
	import Maximize from '@lucide/svelte/icons/maximize-2';
	import Minimize from '@lucide/svelte/icons/minimize-2';
	import X from '@lucide/svelte/icons/x';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import ActorMark from './ActorMark.svelte';
	import Callbacks from './Callbacks.svelte';
	import Differences from './Differences.svelte';
	import Messages from './Messages.svelte';
	import Notes from './Notes.svelte';
	import Side, { type Read } from './Side.svelte';
	import StatusText from './StatusText.svelte';
	import { call } from '#lib/api.js';
	import { changesOf } from '#lib/change.js';
	import { millis, size } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import type { Reading } from '#lib/types.js';

	let { id, tab = $bindable(), wide, show, resize }: { id: string; tab: string; wide: boolean; show: (id: string) => void; resize: () => void } = $props();

	let reading = $state.raw<Reading>();
	let request = $state.raw<Read>({});
	let response = $state.raw<Read>({});
	let marks = $state.raw<string[]>([]);
	let error = $state('');
	let raw = $state(false);
	let seen = '';

	const most = 1 << 18;

	// Read again at each change of the project, and its bytes only if it changed itself.
	$effect(() => {
		void history.version;
		const asked = id;
		const over = new AbortController();
		load(asked, over.signal).catch((e) => {
			if (!over.signal.aborted) [error, reading, seen] = [e.message, undefined, ''];
		});
		return () => over.abort();
	});

	async function load(asked: string, signal: AbortSignal) {
		const r = await call<Reading>('read', { id: asked }, signal);
		const now = JSON.stringify([r.exchange.id, r.exchange.outcome, r.exchange.request_size, r.exchange.response_size, r.exchange.status]);
		if (now !== seen) {
			const part = (side: string, view: string) => call<Reading>('read', { id: asked, side, view, length: most }, signal);
			const side = async (name: 'request' | 'response'): Promise<Read> => {
				if (!r[name]) return {};
				const [head, body] = await Promise.all([part(name, 'head'), part(name, 'body')]);
				return { message: r[name], head: head[name]?.head, body: body[name]?.body };
			};
			const [q, s] = await Promise.all([side('request'), side('response')]);
			const all = r.exchange.base && !r.exchange.open ? await changesOf(asked, r.exchange.base).catch(() => []) : [];
			if (signal.aborted) return;
			[request, response, marks] = [q, s, all.flatMap((c) => (c.after ? [c.after] : []))];
			seen = now;
		}
		[reading, error] = [r, ''];
	}

	const e = $derived(reading?.exchange);
	const tabs = $derived([
		{ key: 'content', name: 'Request and response', count: 0 },
		...(e?.base ? [{ key: 'differences', name: 'Differences', count: 0 }] : []),
		...(reading?.messages ? [{ key: 'messages', name: 'Messages', count: reading.messages.count }] : []),
		...(reading?.hooks ? [{ key: 'callbacks', name: 'Callbacks', count: Object.values(e?.callbacks ?? {}).reduce((a, b) => a + b, 0) }] : []),
		{ key: 'notes', name: 'Notes', count: reading?.notes?.length ?? 0 }
	]);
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
		{#if e?.base}<Button variant="ghost" onclick={() => show(e.base!)}>View original</Button>{/if}
		<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={resize} aria-label={wide ? 'Shrink' : 'Expand'} title="Space">{#if wide}<Minimize />{:else}<Maximize />{/if}</Button>
		<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={() => show('')} aria-label="Close" title="Esc"><X /></Button>
	</div>
	{#if error}
		<p class="text-muted-foreground p-4">{error}</p>
	{:else if reading && e}
		{#if current === 'content'}
			<Tabs.Content value="content" class="grid min-h-0 flex-1 grid-cols-2">
				<div class="overflow-auto px-4 py-3">
					<div class="text-muted-foreground mb-2 flex gap-3.5">
						<button class={['hover:text-foreground', !raw && 'text-foreground']} aria-pressed={!raw} onclick={() => (raw = false)}>Pretty</button>
						<button class={['hover:text-foreground', raw && 'text-foreground']} aria-pressed={raw} onclick={() => (raw = true)}>Raw</button>
						{#if reading.secrets}<span class="ml-auto truncate" title="Names replaced by their values">{reading.secrets.join(', ')}</span>{/if}
					</div>
					{#if reading.request}<Side id={e.id} side="request" read={request} {raw} {marks} />{:else}<p class="text-muted-foreground">No request was read here.</p>{/if}
				</div>
				<div class="overflow-auto border-l px-4 py-3">
					{#if e.not_sent}
						<p><b class="text-fail font-medium">Not sent.</b> {e.not_sent}</p>
					{:else if reading.response}
						<div class="text-muted-foreground mb-2 flex gap-3.5 whitespace-nowrap">
							<StatusText exchange={e} /><span>{size(e.response_size)}</span>
							{#if e.wait_ms !== undefined}<span>{millis(e.wait_ms)}</span>{/if}
							{#if response.body?.encoding}<span>{response.body.encoding}</span>{/if}
							{#if e.assumed}<span class="text-wait">pairing assumed</span>{/if}
							{#if reading.connection}<span class="truncate" title={reading.connection.tls?.cipher}>{reading.connection.remote}{reading.connection.tls?.version ? ', ' + reading.connection.tls.version : ''}</span>{/if}
						</div>
						<Side id={e.id} side="response" read={response} {raw} />
					{:else}
						<p class="text-muted-foreground">{e.open ? 'No answer yet.' : 'The target did not answer.'}</p>
					{/if}
				</div>
			</Tabs.Content>
		{:else}
			<Tabs.Content value={current} class="min-h-0 flex-1 overflow-auto px-4 py-3">
				{#key e.id}
					{#if current === 'differences' && e.base}<Differences exchange={e} base={e.base} />
					{:else if current === 'callbacks'}<Callbacks id={e.id} />
					{:else if current === 'messages'}<Messages id={e.id} count={reading.messages?.count ?? 0} />
					{:else}<Notes {reading} />{/if}
				{/key}
			</Tabs.Content>
		{/if}
	{/if}
</Tabs.Root>
