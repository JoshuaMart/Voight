<script lang="ts">
	import { call } from '#lib/api.js';
	import { textOf } from '#lib/content.js';
	import { date, time } from '#lib/format.js';
	import { history } from '#lib/history.svelte.js';
	import type { OOB } from '#lib/types.js';

	let { id }: { id: string } = $props();

	let oob = $state.raw<OOB>();
	let error = $state('');
	$effect(() => {
		void history.version;
		const asked = id;
		call<OOB>('oob', { id: asked }).then(
			(answer) => asked === id && ((oob = answer), (error = '')),
			(e) => (error = e.message)
		);
	});
</script>

{#if error}<p class="text-muted-foreground">{error}</p>{/if}
{#if oob}
	{#if oob.failing}<p class="text-wait mb-3">Hookd does not answer: {oob.failing}</p>{/if}
	{#each oob.interactions as i (i.id)}
		<section class="mb-5">
			<header class="text-muted-foreground mb-1.5 flex gap-4">
				<b class="text-back font-medium">{i.type.toUpperCase()}</b><span title={date(i.at)}>{time(i.at)}</span><span>from {i.source}</span><span>{i.id}, hook {i.hook}{i.place ? `, in ${i.place}` : ''}</span>
			</header>
			<pre class="font-mono text-xs leading-[1.55] wrap-anywhere whitespace-pre-wrap">{i.content?.binary ?? textOf(i.content?.content)}</pre>
		</section>
	{:else}
		{#each oob.hooks as h (h.id)}<p class="text-muted-foreground">Hook {h.id}{h.place ? ` in ${h.place}` : ''}, {h.state}: nothing received.</p>{/each}
	{/each}
{/if}
