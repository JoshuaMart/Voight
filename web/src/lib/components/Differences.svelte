<script lang="ts">
	import { call } from '#lib/api.js';
	import { changesOf } from '#lib/change.js';
	import type { Comparison, Difference, Exchange } from '#lib/types.js';

	let { exchange, base }: { exchange: Exchange; base: string } = $props();

	const id = $derived(exchange.id);
	const from = $derived(base);
	// Each event of the project gives another object: only an answer that grew is compared again.
	const state = $derived([exchange.status, exchange.outcome, exchange.response_size].join());
	const request = $derived(changesOf(id, from));
	const response = $derived((void state, call<Comparison>('compare', { id: from, with: id })));
	const hows: Record<string, string> = { unlike: 'The bodies have nothing in common.', bytes: 'The bodies differ, and are not text.', markup: 'Only the tags of the page differ.' };

	function lines(c: Comparison): Difference[] {
		const status = (e: Exchange) => String(e.status ?? 'no answer');
		const first = status(c.before) === status(c.after) ? [] : [{ where: 'status', before: status(c.before), after: status(c.after) }];
		return [...first, ...(c.headers ?? []), ...(c.body ?? []).map((d) => ({ ...d, where: 'body ' + d.where }))];
	}
</script>

{#snippet table(title: string, all: Difference[])}
	<tbody>
		<tr><th colspan="3" class="text-muted-foreground pt-3 pb-1 text-left font-sans text-sm font-normal">{title}</th></tr>
		{#each all as d, i (i)}
			<tr class="border-t align-top">
				<th class="text-muted-foreground py-1.5 pr-4 text-left font-normal wrap-anywhere">{d.where}</th>
				<td class="text-muted-foreground py-1.5 pr-4 wrap-anywhere whitespace-pre-wrap">{d.before ?? ''}</td>
				<td class="py-1.5 wrap-anywhere whitespace-pre-wrap">{#if d.after === undefined}<span class="text-muted-foreground font-sans">removed</span>{:else}{d.after}{/if}</td>
			</tr>
		{:else}
			<tr class="border-t"><td colspan="3" class="py-1.5 font-sans">identical</td></tr>
		{/each}
	</tbody>
{/snippet}

<table class="w-full table-fixed font-mono text-xs">
	<colgroup><col class="w-1/5" /><col class="w-2/5" /><col class="w-2/5" /></colgroup>
	<thead class="text-muted-foreground text-left font-sans"><tr><th></th><th class="font-normal">{base}</th><th class="font-normal">{exchange.id}</th></tr></thead>
	{#await request then all}{@render table('Request', all)}{:catch e}<tbody><tr><td colspan="3">{e.message}</td></tr></tbody>{/await}
	{#await response then c}
		{@render table('Response', lines(c))}
	{:catch e}
		<tbody><tr><td colspan="3" class="text-muted-foreground pt-3 font-sans">{e.message}</td></tr></tbody>
	{/await}
</table>
{#await response then c}
	{const shown = $derived((c.headers ?? []).length + (c.body ?? []).length)}
	{#if hows[c.how] && !c.same_body}<p class="text-muted-foreground mt-3">{hows[c.how]}</p>{/if}
	{#if c.count > shown}<p class="text-muted-foreground mt-3">{c.count - shown} more: “voight compare {base} {exchange.id} --from {shown}” lists them.</p>{/if}
{:catch}{/await}
