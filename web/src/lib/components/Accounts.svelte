<script lang="ts">
	import Pieces from './Pieces.svelte';
	import StatusText from './StatusText.svelte';
	import { call } from '#lib/api.js';
	import { jsonPieces, mark, textOf } from '#lib/content.js';
	import { size } from '#lib/format.js';
	import type { Account } from '#lib/repeater.svelte.js';
	import type { Reading } from '#lib/types.js';

	let { accounts, original, show }: { accounts: Account[]; original: string; show: (id: string) => void } = $props();

	const most = 1 << 15; // of each body, since there are several
	const columns = $derived<Account[]>([{ name: 'Original', id: original }, ...accounts]);
	const read = async (id: string) => {
		const { exchange, response } = await call<Reading>('read', { id, side: 'response', view: 'body', length: most });
		return { exchange, body: response?.body };
	};
	const verdict = (a: Account) => (a.same === undefined ? '' : a.same ? 'same body' : 'different');
</script>

<!-- The same request as each account, one column each. -->
<div class="grid h-full auto-cols-[minmax(270px,1fr)] grid-flow-col overflow-auto">
	{#each columns as a (a.name)}
		{const reading = $derived(a.id ? read(a.id) : undefined)}
		<section class="min-w-0 border-r px-4 pb-3 last:border-0">
			<header class="bg-card text-muted-foreground sticky top-0 flex h-11 items-center gap-2.5 whitespace-nowrap">
				<b class="text-foreground font-semibold">{a.name}</b>
				{#if a.id}<button class="hover:text-foreground hover:underline" onclick={() => show(a.id!)}>{a.id}</button>{/if}
				{#if a.id}{#await reading! then { exchange }}<StatusText {exchange} /><span>{size(exchange.response_size)}</span>{:catch}{/await}{/if}
				<span class={a.same ? 'text-wait font-medium' : ''}>{verdict(a)}</span>
			</header>
			{#if a.error}<p class="text-wait wrap-anywhere">{a.error}</p>{/if}
			{#if a.id && !a.error}
				{#await reading! then { body, exchange }}
					{const text = $derived(textOf(body?.content))}
					{#if body?.binary}<p class="text-muted-foreground">{body.binary}, {size(body.size)}</p>
					{:else if text}<pre class="font-mono text-xs leading-[1.55] wrap-anywhere whitespace-pre-wrap"><Pieces pieces={mark(jsonPieces(text) ?? [{ text }], (a.marks ?? []).filter((m) => m.length > 3))} /></pre>
						{#if body!.size > most}<p class="text-wait mt-2">The first {size(most)} of {size(body!.size)}</p>{/if}
					{:else}<p class="text-muted-foreground">{exchange.status ? 'No body.' : 'The target did not answer.'}</p>{/if}
				{:catch e}<p class="text-muted-foreground">{e.message}</p>{/await}
			{/if}
		</section>
	{/each}
</div>
