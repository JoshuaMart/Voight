<script lang="ts">
	let { actor, idle = false }: { actor: string; idle?: boolean } = $props();
</script>

<!-- A square for the owner, an empty one for the browser, a diamond for an agent. -->
<svg viewBox="0 0 10 10" class="size-2.5 shrink-0" aria-hidden="true">
	{#if actor === 'owner'}
		<path d="M1 1h8v8H1z" fill="currentColor" />
	{:else if actor === 'proxy'}
		<path d="M1.6 1.6h6.8v6.8H1.6z" fill="none" stroke="currentColor" stroke-width="1.2" class="text-muted-foreground" />
	{:else if idle}
		<path d="M5 1 9 5 5 9 1 5z" fill="none" stroke="currentColor" stroke-width="1.2" class="text-muted-foreground" />
	{:else}
		<path d="M5 0 10 5 5 10 0 5z" fill="currentColor" />
	{/if}
</svg>
