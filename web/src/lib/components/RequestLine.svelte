<script module lang="ts">
	/** Makes the field that is being typed say that it changed: it is part of what is sent. */
	export const endTyping = () => document.activeElement?.dispatchEvent(new Event('change', { bubbles: true }));
</script>

<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { Tab } from '#lib/repeater.svelte.js';

	let { target, ...props }: { tab: Tab; target: Snippet<[string]> } = $props();
	// Always this one: a field says that it changed when it leaves the page, and the open
	// tab is then another.
	// svelte-ignore state_referenced_locally
	const tab = props.tab;

	/** Gives a field back its value when what was typed is refused, or was written in another way. */
	const settle = async (input: HTMLInputElement, change: Promise<unknown>, now: () => string) => {
		await change;
		input.value = now();
	};

	const box = 'h-full min-w-0 px-2.5 font-mono text-xs outline-none';
</script>

<!-- The first line of a request, and its target, which gets the look of a field. -->
<div class="focus-within:border-ring border-input flex h-8 min-w-0 flex-1 overflow-hidden rounded-lg border">
	<input class={[box, 'w-[76px] font-medium']} value={tab.draft?.method ?? ''} onchange={(e) => settle(e.currentTarget, tab.setMethod(e.currentTarget.value), () => tab.draft?.method ?? '')} aria-label="Method" spellcheck="false" autocomplete="off" />
	{@render target(box)}
	<input class={[box, 'flex-1 border-l']} value={tab.draft?.path ?? ''} onchange={(e) => settle(e.currentTarget, tab.setPath(e.currentTarget.value), () => tab.draft?.path ?? '')} aria-label="Path" spellcheck="false" autocomplete="off" />
</div>
