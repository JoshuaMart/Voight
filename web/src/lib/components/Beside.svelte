<script lang="ts">
	import Callbacks from './Callbacks.svelte';
	import Differences from './Differences.svelte';
	import Messages from './Messages.svelte';
	import Notes from './Notes.svelte';
	import type { Reading } from '#lib/types.js';

	let { reading, tab }: { reading: Reading; tab: string } = $props();

	const e = $derived(reading.exchange);
</script>

<!-- A tab of an exchange other than its messages. -->
{#key e.id}
	{#if tab === 'differences' && e.base}<Differences exchange={e} base={e.base} />
	{:else if tab === 'callbacks'}<Callbacks id={e.id} received={JSON.stringify(e.callbacks ?? {})} />
	{:else if tab === 'messages'}<Messages id={e.id} count={reading.messages?.count ?? 0} />
	{:else}<Notes {reading} />{/if}
{/key}
