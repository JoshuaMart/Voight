<script lang="ts" module>
	import type { Excerpt, Message } from '#lib/types.js';

	/** A request or a response, as far as it was read. */
	export interface Read {
		message?: Message;
		head?: Excerpt;
		body?: Excerpt;
	}
</script>

<script lang="ts">
	import Pieces from './Pieces.svelte';
	import { raw as readRaw } from '#lib/api.js';
	import { decode, headPieces, jsonPieces, lineEnds, mark, textOf, type Piece } from '#lib/content.js';
	import { size } from '#lib/format.js';

	let { id, side, read, raw, marks = [] }: { id: string; side: 'request' | 'response'; read: Read; raw: boolean; marks?: string[] } = $props();

	// More would slow the page down, and the CLI gives all of it.
	const most = 1 << 18;

	const body = $derived(textOf(read.body?.content));
	const pieces = $derived.by((): Piece[] => {
		const head = headPieces(textOf(read.head?.content));
		return mark([...head, { text: '\n\n' }, ...((read.body?.from ?? 0) === 0 && jsonPieces(body) || [{ text: body }])], marks);
	});
	const missing = $derived.by(() => {
		const out: string[] = [];
		if (read.body?.binary) out.push(`${read.body.binary}, ${size(read.body.size)}`);
		else if (read.body && body && read.body.size > new TextEncoder().encode(body).length) out.push(`the first ${size(most)} of ${size(read.body.size)}: “voight read ${id} --${side} --raw” gives all of it`);
		if (read.body?.problem) out.push(read.body.problem);
		for (const n of read.message?.notices ?? []) out.push(n.detail + (n.count > 1 ? ` (${n.count} times)` : ''));
		return out;
	});
	const wire = $derived(raw ? readRaw(id, side) : undefined);
</script>

{#if raw}
	{#await wire then all}
		{#if all}
			{#if all.note}<p class="text-muted-foreground mb-2">{all.note}</p>{/if}
			<pre class="font-mono text-xs leading-[1.55] break-all whitespace-pre-wrap">{lineEnds(decode(all.data.subarray(0, most)))}</pre>
			{#if all.cut || all.data.length > most}<p class="text-wait mt-2">{all.data.length > most ? `The first ${size(most)} of ${size(all.data.length)}` : 'The end was not kept'}</p>{/if}
		{/if}
	{:catch e}
		<p class="text-muted-foreground">{e.message}</p>
	{/await}
{:else}
	<pre class="font-mono text-xs leading-[1.55] wrap-anywhere whitespace-pre-wrap"><Pieces {pieces} /></pre>
	{#each missing as why, i (i)}<p class="text-wait mt-2">{why}</p>{/each}
{/if}
