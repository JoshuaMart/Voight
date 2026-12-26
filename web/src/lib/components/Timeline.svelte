<script lang="ts">
	import StatusText from './StatusText.svelte';
	import { lineEnds } from '#lib/content.js';
	import { actor, date, millis, size, time } from '#lib/format.js';
	import { lengthOf, sectionsOf, type Row } from '#lib/sequence.js';
	import type { Sequence } from '#lib/types.js';

	let { sequence, chosen, open }: { sequence: Sequence; chosen: string; open: (id: string) => void } = $props();

	// More would slow the page down.
	const most = 300;

	let now = $state(Date.now());
	$effect(() => {
		if (sequence.outcome !== 'running') return;
		const tick = setInterval(() => (now = Date.now()), 250);
		return () => clearInterval(tick);
	});

	const known = $derived(lengthOf(sequence, now - Date.parse(sequence.at)));
	const length = $derived(known || 1);
	const sections = $derived(sectionsOf(sequence));
	const bare = (error: string) => error.replace(/^engine: /, '');

	const outcomes: Record<string, string> = { complete: 'complete', running: 'running', refused: 'refused by the scope', unopened: 'not every connection could open', interrupted: 'interrupted, Voight stopped', unwritten: 'its results are not written yet' };

	const place = (from: number, to: number) => `left:${(from / length) * 100}%;width:max(2px,${((to - from) / length) * 100}%)`;
	const at = (ms: number | undefined) => (ms === undefined ? '' : '+' + millis(ms));
	const about = (row: Row) => {
		if (row.kind === 'step') return row.start === undefined ? '' : `${at(row.start)} to ${at(row.end)}`;
		const { sending_ms, sent_ms, answering_ms, answered_ms } = row.span;
		return [sending_ms !== undefined && `sent from ${at(sending_ms)}${sent_ms === undefined ? '' : ' to ' + at(sent_ms)}`, answering_ms !== undefined && `answered from ${at(answering_ms)}${answered_ms === undefined ? '' : ' to ' + at(answered_ms)}`].filter(Boolean).join('\n');
	};

	const columns = 'grid grid-cols-[72px_minmax(0,1fr)_42%] items-center gap-x-3 px-4';
</script>

<div class="flex h-full min-h-0 flex-col">
	<div class="flex h-11 shrink-0 items-center gap-3 border-b px-4 whitespace-nowrap">
		<b class="font-semibold">{sequence.id}</b>
		<span>{actor(sequence.actor)}</span>
		<span class="text-muted-foreground" title={date(sequence.at)}>{time(sequence.at)}</span>
		<span class="text-muted-foreground truncate font-mono text-xs">{sequence.scheme}://{sequence.host}:{sequence.port}</span>
		<span class={['ml-auto', !['complete', 'running'].includes(sequence.outcome) && 'text-wait']}>{outcomes[sequence.outcome] ?? 'ended by: ' + sequence.outcome}{sequence.duration_ms ? (sequence.outcome === 'complete' ? ' in ' : ', ') + millis(sequence.duration_ms) : ''}</span>
	</div>
	{#if sequence.error}<p class="text-wait shrink-0 border-b px-4 py-2 wrap-anywhere">{bare(sequence.error)}</p>{/if}
	<div class="min-h-0 flex-1 overflow-y-auto pb-3 [scrollbar-gutter:stable]">
		{#each sections as { connection: c, rows }, n (n)}
			<div class={[columns, 'text-muted-foreground bg-card sticky top-0 z-10 h-9 border-b text-xs whitespace-nowrap']}>
				<span>{c ? 'Start' : 'Exchange'}</span>
				{#if c}<span class="truncate"><b class="text-foreground font-medium">{c.id || 'connection'}</b>, {c.protocol === 'h2' ? 'HTTP/2' : 'HTTP/1.1'}{c.remote ? ', ' + c.remote : ''}{c.outcome && c.outcome !== 'complete' ? (c.outcome === 'skipped' ? ', not used' : ', ended by: ' + c.outcome) : ''}</span>
				{:else}<span>Connection and request</span>{/if}
				{#if known}<span class="flex justify-between"><span>0</span><span>{millis(length / 2)}</span><span>{millis(length)}</span></span>{/if}
			</div>
			{#if c?.error && !sequence.error?.includes(c.error)}<p class="text-wait border-b border-border/60 px-4 py-1.5 wrap-anywhere">{bare(c.error)}</p>{/if}
			{#each rows.slice(0, most) as row (row.key)}
				{#if row.kind === 'step'}
					<div class={[columns, 'min-h-8 border-b border-border/60 py-1.5 leading-5']} title={about(row)}>
						<span class="text-muted-foreground tabular-nums">{at(row.start)}</span>
						<span class={['wrap-anywhere', row.start === undefined && 'text-muted-foreground']}>{row.text}{#if row.wrong}<span class="text-wait">, {row.wrong}</span>{:else if row.start === undefined && sequence.outcome !== 'running'}, not done{/if}</span>
						<span class="relative h-2.5">{#if row.start !== undefined}<i class="bg-foreground/35 absolute inset-y-0" style={place(row.start, row.end ?? length)}></i>{/if}</span>
					</div>
				{:else}
					{const e = $derived(row.exchange)}
					{const x = $derived(row.span)}
					<button data-row class={[columns, 'hover:bg-muted/50 min-h-8 w-full border-b border-border/60 py-1.5 text-left leading-5 outline-none', chosen === e.id && 'bg-muted hover:bg-muted']} aria-pressed={chosen === e.id} title={about(row)} onclick={() => open(e.id)}>
						<span class="text-muted-foreground">{e.id}</span>
						<span class="flex min-w-0 items-center gap-2.5">{#if row.on}<span class="text-muted-foreground max-w-24 shrink-0 truncate">{row.on}</span>{/if}<span class="truncate font-mono text-xs">{e.method} {e.path}</span><StatusText exchange={e} />{#if e.assumed}<span class="text-wait" title="Nothing proves that this answer is for this request">assumed</span>{/if}</span>
						<span class="relative h-2.5">
							{#if x.sending_ms !== undefined}<i class="bg-foreground/35 absolute inset-y-0" style={place(x.sending_ms, x.sent_ms ?? x.sending_ms)}></i>{/if}
							{#if x.sent_ms !== undefined && x.answering_ms !== undefined && x.answering_ms > x.sent_ms}<i class="bg-foreground/35 absolute top-1/2 h-px" style={place(x.sent_ms, x.answering_ms)}></i>{/if}
							{#if x.answering_ms !== undefined}<i class="bg-foreground absolute inset-y-0" style={place(x.answering_ms, x.answered_ms ?? length)}></i>{/if}
						</span>
					</button>
				{/if}
			{/each}
			{#if rows.length > most}<p class="text-muted-foreground px-4 py-2">{rows.length - most} more lines: “voight read {sequence.id}” has them.</p>{/if}
			{#if c?.unparsed}<p class="text-muted-foreground px-4 py-1.5">{size(c.unparsed)} sent are not read as requests.</p>{/if}
			{#if c?.leftover}
				<div class="px-4 py-2">
					<p class="text-wait">{size(c.leftover.size)} came after the last answer asked for{#if c.leftover_exchange}, <button class="text-foreground hover:underline" onclick={() => open(c.leftover_exchange!)}>with {c.leftover_exchange}</button>{/if}.</p>
					{#if c.leftover.content?.text}<pre class="mt-1 font-mono text-xs leading-[1.55] whitespace-pre-wrap wrap-anywhere">{lineEnds(c.leftover.content.text, false)}</pre>{/if}
				</div>
			{/if}
		{/each}
		{#if sequence.outcome === 'running'}<p class="text-muted-foreground px-4 py-2">The answers come once it is over.</p>{/if}
	</div>
</div>
