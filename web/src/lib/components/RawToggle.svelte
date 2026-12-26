<script lang="ts">
	import type { Snippet } from 'svelte';

	let { raw = $bindable(), children }: { raw: boolean; children?: Snippet } = $props();
</script>

<!-- How messages are shown, and what is said beside it. -->
<div class="text-muted-foreground mb-2 flex gap-3.5">
	<button class={['hover:text-foreground', !raw && 'text-foreground']} aria-pressed={!raw} onclick={() => (raw = false)}>Pretty</button>
	<button class={['hover:text-foreground', raw && 'text-foreground']} aria-pressed={raw} onclick={() => (raw = true)}>Raw</button>
	{@render children?.()}
</div>
