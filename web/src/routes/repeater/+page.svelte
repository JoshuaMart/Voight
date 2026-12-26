<script lang="ts">
	import Plus from '@lucide/svelte/icons/plus';
	import X from '@lucide/svelte/icons/x';
	import RepeaterTab from '#lib/components/RepeaterTab.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { repeater } from '#lib/repeater.svelte.js';

	const tab = $derived(repeater.current);
</script>

<div class="flex h-full flex-col">
	<header class="flex h-14 shrink-0 items-center gap-2 border-b pr-3 pl-4">
		<h1 class="mr-2 text-sm font-semibold">Repeater</h1>
		<div class="flex min-w-0 items-center gap-1 overflow-x-auto [scrollbar-width:none]" role="tablist" aria-label="Open requests">
			{#each repeater.tabs as t (t.key)}
				<span class={['group text-muted-foreground hover:text-foreground flex shrink-0 items-center ', t === tab && 'bg-muted text-foreground shadow-[inset_0_-2px_0_var(--primary)]']}>
					<button role="tab" aria-selected={t === tab} class="flex h-8 items-center gap-2 pr-0.5 pl-3" onclick={() => repeater.show(t)} title={t.from ? 'From ' + t.from : 'Written by hand'}>
						{#if t.dirty}<i class="bg-value size-1.5 " title="Changed, not sent"></i>{/if}
						<span class="max-w-44 truncate">{repeater.name(t)}</span>{#if t.from}<span class="text-muted-foreground">{t.from}</span>{/if}
					</button>
					<button class={['text-muted-foreground hover:text-foreground grid h-8 w-6 place-items-center group-hover:opacity-100 focus-visible:opacity-100', t !== tab && 'opacity-0']} onclick={() => repeater.close(t)} aria-label="Close {repeater.name(t)}"><X class="size-3.5" /></button>
				</span>
			{/each}
		</div>
		<Button variant="ghost" size={tab ? 'icon' : 'default'} class="text-muted-foreground" onclick={() => repeater.blank()} aria-label="New request" title="New request"><Plus />{#if !tab}New request{/if}</Button>
	</header>
	{#if !tab}
		<p class="text-muted-foreground px-4 py-3">No open request. “Open in Repeater” in the history opens one.</p>
	{:else}
		{#key tab.key}
			<RepeaterTab {tab} />
		{/key}
	{/if}
</div>
