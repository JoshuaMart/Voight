<script lang="ts">
	import X from '@lucide/svelte/icons/x';
	import { lineEnds } from '#lib/content.js';
	import type { Place } from '#lib/draft.js';
	import { size } from '#lib/format.js';

	let { place, name, changed, refused, set, remove }: { place: Place; name: string; changed: boolean; refused: number; set: (text: string) => void; remove?: () => void } = $props();

	const shown = $derived(lineEnds(place.text ?? '', true));
	const several = $derived(/[\n]/.test(shown) || shown.length > 400);
	// svelte-ignore state_referenced_locally
	let text = $state(shown);
	let asked: string | undefined; // Enter and the end of the typing both say that it changed
	$effect(() => {
		void refused;
		text = shown;
		asked = undefined;
	});

	function commit() {
		if (text === shown || text === asked) return;
		asked = text;
		set(text);
	}

	const box = 'focus:bg-muted w-full min-w-0 px-1.5 font-mono text-xs outline-none';
</script>

<div class={['group hover:bg-muted/50 grid grid-cols-[minmax(110px,26%)_minmax(0,1fr)_26px] ', several ? 'items-start' : 'items-center']}>
	<span class="text-muted-foreground truncate font-mono text-xs leading-[30px]" title={name}>{name}</span>
	{#if place.text === undefined}
		<span class="text-muted-foreground px-1.5">{size(atob(place.value.base64 ?? '').length)} that are not text</span>
	{:else if several}
		<textarea bind:value={text} onchange={commit} aria-label={name} spellcheck="false" rows={Math.min(16, Math.max(2, shown.split('\n').length))} class={[box, 'my-0.5 block resize-y py-1 leading-[1.55]', changed && 'bg-mark text-value focus:bg-mark']}></textarea>
	{:else}
		<input bind:value={text} onchange={commit} onkeydown={(e) => e.key === 'Enter' && commit()} aria-label={name} spellcheck="false" autocomplete="off" class={[box, 'h-[26px] text-ellipsis', changed && 'bg-mark text-value focus:bg-mark']} />
	{/if}
	{#if remove}<button class="text-muted-foreground hover:text-foreground grid h-[30px] place-items-center opacity-0 group-hover:opacity-100 focus-visible:opacity-100" onclick={remove} aria-label="Remove {name}"><X class="size-3.5" /></button>{/if}
</div>
