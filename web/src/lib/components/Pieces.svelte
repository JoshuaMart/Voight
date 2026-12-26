<script lang="ts">
	import type { Piece } from '#lib/content.js';

	let { pieces }: { pieces: Piece[] } = $props();

	const looks = { dim: 'text-muted-foreground', strong: 'font-medium', mark: 'rounded-sm bg-mark' };
</script>

<!-- A target wrote this: it is only ever text. -->
{#each pieces as { text, kind }, i (i)}<span class={kind && looks[kind]}>{text}</span>{/each}
