<script lang="ts">
	let { actor }: { actor: string } = $props();
</script>

<!-- A disc for the owner, a ring for the browser, a diamond for an agent. -->
<svg viewBox="0 0 10 10" class="size-2.5 shrink-0" aria-hidden="true">
	{#if actor === 'owner'}
		<circle cx="5" cy="5" r="4.5" fill="currentColor" />
	{:else if actor === 'proxy'}
		<circle cx="5" cy="5" r="3.8" fill="none" stroke="currentColor" stroke-width="1.2" class="text-muted-foreground" />
	{:else}
		<path d="M5 0 10 5 5 10 0 5z" fill="currentColor" />
	{/if}
</svg>
