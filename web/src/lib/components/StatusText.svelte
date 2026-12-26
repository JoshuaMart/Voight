<script lang="ts">
	import { status } from '#lib/format.js';
	import type { Exchange } from '#lib/types.js';

	let { exchange }: { exchange: Exchange } = $props();

	const s = $derived(status(exchange));
	const tones = { '': 'text-foreground/80', dim: 'text-muted-foreground', wait: 'font-medium text-wait', fail: 'font-medium text-fail' };
</script>

<span class={['whitespace-nowrap', tones[s.tone]]} title={s.why}>{s.text}{#if s.why && s.tone !== 'fail'}<span class="text-wait" aria-label={s.why}>&thinsp;*</span>{/if}</span>
