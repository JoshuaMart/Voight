<script lang="ts">
	import { untrack } from 'svelte';

	let { label, value, placeholder, save: given, class: width = 'w-[calc(100%+10px)]', after = '', lines = false }: { label: string; value: string; placeholder: string; save: (text: string) => Promise<string>; class?: string; after?: string; lines?: boolean } = $props();

	// For the project that it shows, until the end.
	const save = untrack(() => given);

	let typed = $state<string>(); // nothing while it is not changed
	let before = $state('');
	let refused = $state('');

	async function leave() {
		if (typed === undefined) return;
		if (typed.trim() === value) return forget();
		const sent = typed;
		refused = await save(sent);
		if (!refused && typed === sent) forget();
	}

	const forget = () => ((typed = undefined), (refused = ''));

	function key(event: KeyboardEvent) {
		const input = event.currentTarget as HTMLInputElement | HTMLTextAreaElement;
		if (event.key === 'Enter' && !lines) leave();
		if (event.key !== 'Escape') return;
		event.stopPropagation();
		forget();
		input.value = value;
		input.blur();
	}
</script>

<!-- A value that is saved when its field is left, or with Enter when it has one line. Escape gives it back. -->
<div class="grid grid-cols-[190px_minmax(0,1fr)] border-b border-border/60 py-1">
	<label class="text-muted-foreground flex h-8 items-center" for={label}>{label}</label>
	<div class="min-w-0">
		<span class="flex items-center gap-2.5">
			{#if lines}<textarea id={label} rows={Math.min((typed ?? value).split('\n').length, 8)} class={['hover:border-input focus-visible:border-ring border-border placeholder:text-muted-foreground -ml-2.5 min-w-0 resize-y border px-2.5 py-1.5 font-mono text-xs leading-5 outline-none placeholder:font-sans placeholder:text-sm', width, refused && 'border-wait']} value={typed ?? value} {placeholder} aria-invalid={!!refused} spellcheck="false" autocomplete="off" onfocus={() => (before = value)} oninput={(e) => (typed = e.currentTarget.value)} onblur={leave} onkeydown={key}></textarea>
			{:else}<input id={label} class={['hover:border-input focus-visible:border-ring border-border placeholder:text-muted-foreground -ml-2.5 h-8 min-w-0 border px-2.5 font-mono text-xs outline-none placeholder:font-sans placeholder:text-sm', width, refused && 'border-wait']} value={typed ?? value} {placeholder} aria-invalid={!!refused} spellcheck="false" autocomplete="off" onfocus={() => (before = value)} oninput={(e) => (typed = e.currentTarget.value)} onblur={leave} onkeydown={key} />{/if}
			{#if after && (typed ?? value)}<span class="text-muted-foreground whitespace-nowrap">{after}</span>{/if}
		</span>
		{#if refused}<p class="text-wait pb-1.5 wrap-anywhere" role="alert">{refused}</p>
		{:else if typed !== undefined && value !== before}<p class="text-wait pb-1.5 wrap-anywhere">Changed meanwhile to: {value || placeholder}</p>{/if}
	</div>
</div>
