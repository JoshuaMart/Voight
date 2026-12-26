<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { call } from '#lib/api.js';
	import { actor, date } from '#lib/format.js';
	import type { Reading } from '#lib/types.js';

	let { reading }: { reading: Reading } = $props();

	let text = $state('');
	let tag = $state('');
	let error = $state('');

	// The stream of events shows the result.
	async function note(change: { text?: string; tag?: string[]; untag?: string[] }) {
		try {
			await call('note', { id: reading.exchange.id, ...change });
			error = '';
			return true;
		} catch (e) {
			error = (e as Error).message;
			return false;
		}
	}
</script>

{#each reading.notes ?? [] as n, i (i)}
	<p class="mb-3 max-w-[78ch] text-sm leading-relaxed whitespace-pre-wrap">{n.text}<br /><span class="text-muted-foreground">{actor(n.actor)}, {date(n.at)}</span></p>
{/each}
<form class="flex max-w-[78ch] gap-2" onsubmit={async (e) => { e.preventDefault(); if (text.trim() && (await note({ text }))) text = ''; }}>
	<Input bind:value={text} placeholder="Add a note" aria-label="Note" />
	<Button type="submit" variant="outline">Add</Button>
</form>
<form class="mt-3 flex max-w-[78ch] flex-wrap items-center gap-2" onsubmit={async (e) => { e.preventDefault(); if (tag.trim() && (await note({ tag: [tag.trim()] }))) tag = ''; }}>
	{#each reading.exchange.tags ?? [] as t (t)}
		<span class="bg-accent flex h-7 items-center rounded px-2 text-xs">{t}<button type="button" class="text-muted-foreground hover:text-foreground ml-1.5" aria-label="Remove the tag {t}" onclick={() => note({ untag: [t] })}>×</button></span>
	{/each}
	<Input bind:value={tag} placeholder="Add a tag" aria-label="Tag" class="h-7 w-32" />
</form>
{#if error}<p class="text-wait mt-2">{error}</p>{/if}
