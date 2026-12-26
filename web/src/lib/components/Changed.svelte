<script lang="ts">
	import { changesOf, summary } from '#lib/change.js';
	import type { Exchange } from '#lib/types.js';

	let { exchange }: { exchange: Exchange } = $props();
</script>

<!-- A request still being sent may grow. -->
{#if exchange.base && !exchange.open}
	{#await changesOf(exchange.id, exchange.base) then all}
		{summary(all) || 'unchanged'}
	{:catch}
		<!-- its request was not kept: the exchange says so -->
	{/await}
{/if}
