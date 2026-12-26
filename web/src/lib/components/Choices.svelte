<script lang="ts">
	import ActorMark from './ActorMark.svelte';

	interface Choice {
		value: string;
		name: string;
		count?: number;
		/** Whose mark comes before the name. */
		actor?: string;
	}
	let { all, value, pick, label }: { all: Choice[]; value: string; pick: (value: string) => void; label: string } = $props();
</script>

<div class="border-input divide-input flex h-8 shrink-0 divide-x border" role="group" aria-label={label}>
	{#each all as c (c.value)}
		<button class={['text-muted-foreground hover:text-foreground focus-visible:outline-ring flex items-center gap-1.5 px-2 -outline-offset-1 focus-visible:outline min-[1400px]:px-3', c.value === value && 'bg-muted text-foreground']} aria-pressed={c.value === value} onclick={() => pick(c.value)}>
			{#if c.actor}<ActorMark actor={c.actor} />{/if}{c.name}{#if c.count !== undefined}<span class="text-muted-foreground">{c.count}</span>{/if}
		</button>
	{/each}
</div>
