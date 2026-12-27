<script lang="ts">
	import * as Command from '#lib/components/ui/command/index.js';
	import ActorMark from './ActorMark.svelte';
	import StatusText from './StatusText.svelte';
	import { Palette } from '#lib/palette.svelte.js';

	let { open = $bindable(), show }: { open: boolean; show: (id: string) => void } = $props();

	const palette = new Palette(() => open, () => (open = false), (id) => show(id));
</script>

<!-- The daemon searches the exchanges, so the list is not filtered again. -->
<Command.Dialog bind:open shouldFilter={false} title="Search" description="An exchange, a text, or an action" class="top-[13vh]! sm:max-w-[640px]">
	<Command.Input bind:value={palette.text} placeholder="An exchange, a text, an action" />
	<Command.List class="max-h-96">
		{#if palette.error}<p class="text-wait px-3 py-2">{palette.error}</p>{/if}
		{#each palette.groups as group (group.heading)}
			<Command.Group heading={group.heading}>
				{#each group.items as item (item.name)}
					<Command.Item value={item.name} onSelect={() => palette.choose(item)}>
						{#if item.exchange}
							{const e = $derived(item.exchange)}
							<ActorMark actor={e.actor} /><span class="text-muted-foreground">{e.id}</span>
							<span class="truncate font-mono text-xs">{e.method} {e.path}</span><Command.Shortcut class="tracking-normal"><StatusText exchange={e} /></Command.Shortcut>
						{:else}{item.name}{/if}
					</Command.Item>
				{/each}
			</Command.Group>
		{/each}
	</Command.List>
</Command.Dialog>
