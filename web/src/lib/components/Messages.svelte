<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import { call } from '#lib/api.js';
	import { textOf } from '#lib/content.js';
	import { date, size, time } from '#lib/format.js';
	import type { Reading, WebSocketMessage } from '#lib/types.js';

	let { id, count }: { id: string; count: number } = $props();

	let shown = $state.raw<WebSocketMessage[]>([]);
	let error = $state('');

	async function more() {
		try {
			const r = await call<Reading>('read', { id, side: 'messages', from: shown.length + 1 });
			shown = [...shown, ...(r.messages?.shown ?? [])];
			error = '';
		} catch (e) {
			error = (e as Error).message;
		}
	}
	more();
</script>

{#each shown as m (m.number)}
	<div class="grid grid-cols-[48px_72px_80px_64px_minmax(0,1fr)] gap-x-2 border-b py-1.5">
		<span class="text-muted-foreground">{m.number}</span>
		<span class="text-muted-foreground" title={date(m.at)}>{time(m.at)}</span>
		<span>{m.outgoing ? 'sent' : 'received'}</span>
		<span class="text-muted-foreground">{m.kind === 'text' ? size(m.size) : m.kind}</span>
		<pre class="font-mono text-xs leading-5 wrap-anywhere whitespace-pre-wrap">{m.content.binary ?? textOf(m.content.content)}</pre>
	</div>
{/each}
{#if error}<p class="text-muted-foreground mt-2">{error}</p>{/if}
{#if shown.length < count}<Button variant="outline" size="sm" class="mt-3" onclick={more}>Next messages, {count - shown.length} left</Button>{/if}
