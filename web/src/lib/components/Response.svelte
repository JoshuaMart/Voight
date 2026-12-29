<script lang="ts">
	import Side from './Side.svelte';
	import StatusText from './StatusText.svelte';
	import type { Shown } from '#lib/exchange.svelte.js';
	import { millis, size } from '#lib/format.js';

	let { shown, raw }: { shown: Shown; raw: boolean } = $props();

	const reading = $derived(shown.reading!);
	const e = $derived(reading.exchange);
</script>

{#if e.not_sent}
	<p><b class="text-fail font-medium">Not sent.</b> {e.not_sent}</p>
{:else if reading.response}
	<div class="text-muted-foreground mb-2 flex gap-3.5 whitespace-nowrap">
		<StatusText exchange={e} /><span>{size(e.response_size)}</span>
		{#if e.wait_ms !== undefined}<span>{millis(e.wait_ms)}{e.whole_ms !== undefined ? `, whole in ${millis(e.whole_ms)}` : ''}</span>{/if}
		{#if shown.response.body?.encoding}<span>{shown.response.body.encoding}</span>{/if}
		{#if e.assumed}<span class="text-wait">pairing assumed</span>{/if}
		{#if reading.connection}<span class="truncate" title={reading.connection.tls?.cipher}>{reading.connection.remote}{reading.connection.tls?.version ? ', ' + reading.connection.tls.version : ''}</span>{/if}
	</div>
	<Side id={e.id} side="response" read={shown.response} {raw} />
{:else}
	<p class="text-muted-foreground">{e.open ? 'No answer yet.' : 'The target did not answer.'}</p>
{/if}
