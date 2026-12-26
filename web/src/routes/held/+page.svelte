<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import HeldBar from '#lib/components/HeldBar.svelte';
	import RequestEditor from '#lib/components/RequestEditor.svelte';
	import Response from '#lib/components/Response.svelte';
	import Side from '#lib/components/Side.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import { repeat } from '#lib/actions.js';
	import { Shown } from '#lib/exchange.svelte.js';
	import { held, type Waiting } from '#lib/held.svelte.js';
	import { repeater } from '#lib/repeater.svelte.js';

	let now = $state(Date.now());
	onMount(() => {
		const tick = setInterval(() => (now = Date.now()), 250);
		return () => clearInterval(tick);
	});

	const shown = $derived(held.shown);
	const last = new Shown(() => held.last?.exchange ?? '');
	const reading = $derived(last.reading?.exchange.id === held.last?.exchange ? last.reading : undefined);
	let raw = $state(false);

	const left = (w: Waiting) => Math.ceil(Math.min(w.wait, Math.max(0, w.until - now)) / 1000);
	const times = { 60: '1 minute', 120: '2 minutes', 300: '5 minutes' } as Record<number, string>;
	const seconds = $derived(held.when.seconds ?? 60);

	function keep() {
		const { unsent, exchange } = held.last!;
		repeater.take(unsent!, exchange);
		held.last = { ...held.last!, unsent: undefined };
		goto('/repeater');
	}

	const field = 'focus-visible:border-ring border-input h-8 min-w-0 rounded-lg border px-2.5 font-mono text-xs outline-none';
</script>

{#snippet condition(name: 'method' | 'host' | 'path', label: string, any: string, width: string)}
	<input class={[field, width]} value={held.when[name] ?? ''} onchange={(e) => held.set({ [name]: e.currentTarget.value.trim() })} onkeydown={(e) => e.key === 'Enter' && e.currentTarget.blur()} placeholder={any} aria-label={label} title={label} spellcheck="false" autocomplete="off" />
{/snippet}

<div class="flex h-full flex-col">
	<header class="flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4 whitespace-nowrap">
		<h1 class="mr-2 text-sm font-semibold">Held</h1>
		{@render condition('method', 'Method to hold', 'Any method', 'w-28')}
		{@render condition('host', 'Host to hold, such as *.lab.test', 'Any host', 'w-56')}
		{@render condition('path', 'Part of the path to hold', 'Any path', 'flex-1')}
		<Select.Root type="single" value={String(seconds)} onValueChange={(value) => held.set({ seconds: Number(value) })}>
			<Select.Trigger aria-label="How long a request waits" title="How long a request waits before it leaves unchanged">{times[seconds]}</Select.Trigger>
			<Select.Content align="end">{#each Object.entries(times) as [value, label] (value)}<Select.Item {value} {label} />{/each}</Select.Content>
		</Select.Root>
		{#if held.on}<Button variant="outline" class="w-28" onclick={() => held.stop()} title="What waits leaves unchanged">Stop holding</Button>
		{:else}<Button class="w-28" onclick={() => held.start()}>Hold requests</Button>{/if}
	</header>

	{#if held.waiting.length > 1}
		<div class="flex h-11 shrink-0 items-center gap-1 border-b pr-3 pl-4">
			<div class="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto [scrollbar-width:none]" role="tablist" aria-label="Requests held">
				{#each held.waiting as w (w.request.id)}
					<button role="tab" aria-selected={w === shown} class={['text-muted-foreground hover:text-foreground flex h-8 shrink-0 items-center gap-2 rounded-lg px-3', w === shown && 'bg-muted text-foreground']} onclick={() => (held.current = w.request.id)} title="{w.request.method} {w.request.path}">
						<span class="max-w-44 truncate">{w.request.path.split('?')[0].split('/').slice(-2).join('/') || w.request.path}</span><span class="text-wait tabular-nums">{left(w)} s</span>
					</button>
				{/each}
			</div>
			<Button variant="ghost" onclick={() => held.pass()}>Send all {held.waiting.length} unchanged</Button>
		</div>
	{/if}

	{#if shown}{#key shown.request.id}<HeldBar waiting={shown} {now} />{/key}{/if}

	{#if held.error}<p class="text-wait shrink-0 border-b px-4 py-2" role="alert">{held.error}</p>{/if}

	<div class={['grid min-h-0 flex-1', shown && 'grid-cols-2']}>
		{#if shown}{#key shown.request.id}<RequestEditor tab={shown.tab} />{/key}{/if}
		<div class={['flex min-h-0 min-w-0 flex-col', shown && 'border-l']}>
			{#if held.last}
				{const gone = $derived(held.last)}
				<div class="flex h-11 shrink-0 items-center gap-3 border-b pr-2 pl-4 whitespace-nowrap">
					{const sent = $derived(reading?.exchange ?? gone.request)}
					{#if gone.exchange}<b class="font-semibold">{gone.exchange}</b>{/if}
					{#if sent}<span class="truncate font-mono text-xs">{sent.method} {sent.path}</span>{/if}
					<span class="text-muted-foreground">{gone.not_sent ? '' : (gone.expired ? 'left unchanged, its time was over' : 'was sent') + (gone.exchange ? '' : ', and is not recorded')}</span>
					<span class="ml-auto"></span>
					{#if gone.exchange && !gone.unsent}<Button variant="ghost" onclick={() => repeat(gone.exchange!)}>Open in Repeater</Button>{/if}
				</div>
				{#if gone.unsent}
					<p class="text-wait flex shrink-0 items-center gap-3 border-b px-4 py-2">Your changes were not sent.<button class="text-foreground hover:underline" onclick={keep}>Open them in Repeater</button></p>
				{/if}
				<div class="min-h-0 flex-1 overflow-auto px-4 py-3">
					{#if gone.not_sent}
						<p><b class="text-fail font-medium">Not sent.</b> {gone.not_sent}</p>
					{:else if reading}
						<div class="text-muted-foreground mb-2 flex gap-3.5">
							<button class={['hover:text-foreground', !raw && 'text-foreground']} aria-pressed={!raw} onclick={() => (raw = false)}>Pretty</button>
							<button class={['hover:text-foreground', raw && 'text-foreground']} aria-pressed={raw} onclick={() => (raw = true)}>Raw</button>
						</div>
						{#if shown}<Response shown={last} {raw} />
						{:else}
							<div class="grid grid-cols-2 gap-8">
								<div class="min-w-0"><Side id={reading.exchange.id} side="request" read={last.request} {raw} /></div>
								<div class="min-w-0"><Response shown={last} {raw} /></div>
							</div>
						{/if}
					{:else if last.error}<p class="text-muted-foreground">{last.error}</p>{/if}
				</div>
			{:else}
				<p class="text-muted-foreground px-4 py-3">
					{#if shown}Nothing has left for the target yet.
					{:else if held.on}Waiting for a request of the browser. The next one that matches stops here, and its page waits with it.
					{:else}The requests of the browser go through. Hold them to read and change each one before it leaves.{/if}
				</p>
			{/if}
		</div>
	</div>
</div>
