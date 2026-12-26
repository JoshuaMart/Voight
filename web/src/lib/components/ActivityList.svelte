<script lang="ts">
	import { activity, exchangeOf, type Line } from '#lib/activity.svelte.js';
	import { date, span, time } from '#lib/format.js';
	import { countsOf } from '#lib/sequence.js';
	import type { Call, Exchange, Interaction } from '#lib/types.js';
	import StatusText from './StatusText.svelte';

	let { line: chosen, open, now }: { line: string; open: (line: Line, id?: string) => void; now: number } = $props();

	let list = $state<HTMLElement>();
	let room = $state(0);

	// What a call that names nothing is about.
	const all: Record<string, string> = { search: 'everything', sequences: 'all the sequences', configure: 'the settings in force', oob: 'all the hooks', activity: 'all the agents', sitemap: 'all the routes', proxy: 'the state of the proxy', 'proxy/certificate': 'the certificate of the proxy', projects: 'all the projects' };
	const shown = 3; // exchanges of a call, one by one

	function scrolled() {
		if (list && list.scrollHeight - list.scrollTop - room < 1200) activity.older();
	}

	// The first page may leave room, and nothing to scroll.
	$effect(() => {
		if (activity.more && list && list.scrollHeight <= room) activity.older();
	});

	$effect(() => {
		if (chosen) list?.querySelector(`[data-line="${chosen}"]`)?.scrollIntoView({ block: 'nearest' });
	});

	// A call for the callbacks may also make hooks, so it stays as bright as a send.
	const looks = (c: Call) => c.kind === 'read' && c.name !== 'oob';
	const first = (i: Interaction) => (i.content?.content?.text ?? i.content?.binary ?? '').split('\n')[0];

	const columns = 'grid grid-cols-[64px_84px_minmax(0,1fr)_240px] min-[1700px]:grid-cols-[68px_92px_minmax(0,1fr)_320px] gap-x-3 px-4';
</script>

{#snippet made(l: Line, e: Exchange)}
	<button class="hover:text-foreground flex items-center gap-2 text-left hover:underline" onclick={(event) => (event.stopPropagation(), open(l, e.id))}>
		<span class="text-muted-foreground">{e.id}</span><StatusText exchange={e} />{#if e.callbacks}<span class="text-back font-medium">{Object.keys(e.callbacks).join(' + ').toUpperCase()}</span>{/if}
	</button>
{/snippet}

<div class="flex h-full min-h-0 flex-col">
	<div class={[columns, 'text-muted-foreground bg-background h-8 shrink-0 items-center border-b text-xs']}><span>Time</span><span>Call</span><span>What it asked</span><span>Result</span></div>
	<div bind:this={list} bind:clientHeight={room} onscroll={scrolled} class="min-h-0 flex-1 overflow-y-auto" role="list" aria-label="Calls">
		{#if activity.loaded && activity.lines.length === 0}<p class="text-muted-foreground px-4 py-3">Nothing of this kind.</p>{/if}
		{#each activity.lines as l (l.key)}
			{const can = $derived(exchangeOf(l) !== '')}
			<!-- The arrows of the page go from line to line, and the identifiers are buttons. -->
			<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
			<div role="listitem" data-line={l.key} aria-current={chosen === l.key ? 'true' : undefined} class={[columns, 'items-start border-b border-border/60 py-1.5 leading-5', can && 'cursor-default', chosen === l.key ? 'chosen' : can && 'hover:bg-muted/50']} onclick={() => open(l)}>
				<span class="text-muted-foreground" title={date(l.at)}>{time(l.at)}</span>
				{#if l.callback}
					{const i = $derived(l.callback)}
					<span class="text-back">callback</span>
					<span class="truncate">{i.type.toUpperCase()} from {i.source} <span class="text-muted-foreground font-mono text-xs">{first(i)}</span></span>
					<span class="text-muted-foreground">{i.exchange ?? i.hook}</span>
				{:else}
					{const c = $derived(l.call)}
					<span class={['truncate', c.error ? 'text-fail' : 'text-muted-foreground']}>{c.name.replace('projects/', '')}</span>
					<div class="min-w-0">
						<p class={['break-words whitespace-pre-line', looks(c) && 'text-muted-foreground']}>{#if c.about}{c.about}&ensp;{/if}{c.asked ?? ''}{#if !c.about && !c.asked && !c.error}<span class="text-muted-foreground">{all[c.name] ?? ''}</span>{/if}</p>
						{#if c.error}<p class="text-fail break-words whitespace-pre-line">{c.error}</p>{/if}
					</div>
					<div class="min-w-0">
						{#if !c.ended_at}<span class="tabular-nums">running, {span(now - Date.parse(c.at))}</span>
						{:else if c.exchanges && c.made! <= shown}
							{#each c.exchanges as e (e.id)}{@render made(l, e)}{/each}
						{:else if c.exchanges}
							<p class="truncate"><button class="hover:text-foreground text-muted-foreground hover:underline" onclick={(event) => (event.stopPropagation(), open(l))}>{c.exchanges[0].id}</button> <span class="text-muted-foreground">and {c.made! - 1} more</span></p>
							<p>{countsOf(c.statuses)}</p>
						{:else}<span class="text-muted-foreground">{c.found ?? ''}</span>{/if}
						{#if c.name === 'sequence' && c.exchanges?.[0]?.sequence}<a href="/sequences/{c.exchanges[0].sequence}" class="text-muted-foreground hover:text-foreground hover:underline" onclick={(event) => event.stopPropagation()}>Sequence {c.exchanges[0].sequence}</a>{/if}
					</div>
				{/if}
			</div>
		{/each}
		{#if activity.left > 0}<p class="text-muted-foreground px-4 py-2">{activity.left} older callbacks are not listed here: see “Callbacks”.</p>{/if}
	</div>
</div>
