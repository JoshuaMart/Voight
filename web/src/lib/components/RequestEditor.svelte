<script lang="ts">
	import ChevronDown from '@lucide/svelte/icons/chevron-down';
	import Undo from '@lucide/svelte/icons/undo-2';
	import { Button, buttonVariants } from '#lib/components/ui/button/index.js';
	import * as Menu from '#lib/components/ui/dropdown-menu/index.js';
	import * as Tabs from '#lib/components/ui/tabs/index.js';
	import FieldRow from './FieldRow.svelte';
	import { fromLineEnds, lineEnds } from '#lib/content.js';
	import { changed as changesIn, places, valueFor, wrongLength, type Place } from '#lib/draft.js';
	import { everyone, repeater, type Tab } from '#lib/repeater.svelte.js';

	let { tab }: { tab: Tab } = $props();

	// More would slow the page down.
	const mostRows = 400;
	const mostText = 1 << 20;

	const all = $derived(places(tab.draft));
	const changed = $derived(tab.original ? changesIn(all, places(tab.original)) : new Set<string>());
	const multipart = $derived(all.some((p) => p.part === 'header' && p.name.toLowerCase() === 'content-type' && /^\s*multipart\//i.test(p.text ?? '')));
	const inBody = $derived(all.filter((p) => ['form', 'json', 'body'].includes(p.part)));
	const bodyPart = $derived(inBody[0]?.part ?? 'form');
	const sections = $derived([
		{ name: 'Parameters', part: 'query', rows: all.filter((p) => p.part === 'query'), add: true },
		{ name: 'Body', part: bodyPart, rows: inBody, add: bodyPart !== 'body' && !(inBody.length === 0 && /^(GET|HEAD)$/i.test(tab.draft?.method ?? '')) },
		{ name: 'Cookies', part: 'cookie', rows: all.filter((p) => p.part === 'cookie'), add: true },
		{ name: 'Headers', part: 'header', rows: all.filter((p) => p.part === 'header'), add: true }
	]);

	// The lengths follow the body, and are not a change of anybody.
	const named = $derived(new Set(tab.edits.map((e) => e.name?.toLowerCase())));
	const isChanged = (p: Place) => changed.has(p.key) && !(p.key === 'header content-length 0' && !named.has('content-length'));

	const set = (p: Place, text: string) => tab.apply({ op: 'set', part: p.part, ...(p.name && { name: p.name }), ...(p.part !== 'body' && { index: p.index }), ...valueFor(p.part, text, multipart) });

	let adding = $state('');
	let name = $state('');
	let value = $state('');

	async function add(part: string) {
		if (!name.trim()) return;
		const before = tab.refused;
		await tab.apply({ op: 'add', part, name: name.trim(), ...valueFor(part, value, multipart) });
		if (tab.refused === before) adding = name = value = '';
	}

	const conversions = [
		['GET to POST', 'POST'],
		['POST to GET', 'GET'],
		['Body to form', 'form'],
		['Body to JSON', 'json'],
		['Body to multipart', 'multipart'],
		['Body to XML', 'xml']
	];

	// The bytes as text. Some cannot be: they would not come back as they were.
	const listing = $derived(tab.protocol === 'h2');
	const bytes = $derived(tab.raw ?? tab.draft?.request);
	const typed = $derived(lineEnds(bytes?.text ?? '', listing));
	const why = $derived(
		!bytes ? ''
		: bytes.text === undefined || fromLineEnds(typed, listing) !== bytes.text ? 'These bytes are not all text, so they cannot be typed here. Structured keeps them as they are.'
		: bytes.text.length > mostText ? 'This request is too long to be typed here. Structured changes a part of it.'
		: ''
	);
	const wrong = $derived(listing ? undefined : wrongLength(bytes?.text ?? ''));

	let area = $state<HTMLTextAreaElement>();
	$effect(() => {
		// What is typed is there already, and writing it again would move the cursor.
		if (area && area.value !== typed) area.value = typed;
	});

	function key(event: KeyboardEvent) {
		if (event.key === 'Enter' && event.shiftKey && !listing) {
			event.preventDefault();
			document.execCommand('insertText', false, '\u240a\n'); // the only way that can be undone
		}
	}
</script>

<Tabs.Root value={tab.mode} onValueChange={(mode) => { tab.mode = mode as Tab['mode']; repeater.save(); }} class="h-full min-h-0 gap-0">
	<div class="flex h-11 shrink-0 items-center gap-1 border-b pr-2 pl-4">
		<Tabs.List variant="line" class="h-11! gap-4 p-0">
			<Tabs.Trigger value="structured" class="h-11 flex-none px-0 font-normal after:bottom-0! dark:border-0">Structured</Tabs.Trigger>
			<Tabs.Trigger value="raw" class="h-11 flex-none px-0 font-normal after:bottom-0! dark:border-0">Raw</Tabs.Trigger>
		</Tabs.List>
		<span class="ml-auto"></span>
		{#if tab.past.length > 0}<Button variant="ghost" size="icon" class="text-muted-foreground" onclick={() => tab.undo()} aria-label="Undo the last change" title="Undo the last change"><Undo /></Button>{/if}
		<Menu.Root>
			<Menu.Trigger class={buttonVariants({ variant: 'ghost' })}>Convert<ChevronDown class="text-muted-foreground" /></Menu.Trigger>
			<Menu.Content align="end" class="w-44">
				{#each conversions as [label, to] (to)}<Menu.Item onSelect={() => tab.apply({ op: 'convert', to })}>{label}</Menu.Item>{/each}
			</Menu.Content>
		</Menu.Root>
	</div>
	<!-- Said for both views: a conversion or an edit is asked from each. -->
	{#if tab.error}<p class="text-wait shrink-0 border-b px-4 py-2 wrap-anywhere" role="alert">{tab.error}</p>{/if}
	{#if tab.draft?.lost}
		<ul class="text-muted-foreground max-h-24 shrink-0 overflow-auto border-b px-4 py-2">
			{#each tab.draft.lost as l, i (i)}<li>{l.field ? l.field + ': ' : ''}{l.what}</li>{/each}
		</ul>
	{/if}
	<Tabs.Content value="structured" class="min-h-0 flex-1 overflow-auto px-4 pt-1 pb-3">
		{#if tab.as && !tab.raw}
			<p class="text-muted-foreground pt-2 pb-1.5">{tab.as === everyone ? 'Each account' : tab.as === 'anonymous' ? 'Anonymous' : tab.as}{tab.as === 'anonymous' ? ': the authentication below is removed when it is sent.' : ' puts its own authentication in place of the one below when it is sent.'}</p>
		{/if}
		{#each sections as s (s.name)}
			{#if s.rows.length > 0 || s.add}
				<h3 class="text-muted-foreground flex h-8 items-center gap-3 text-xs">{s.name}{#if s.add}<button class="hover:text-foreground" onclick={() => { adding = adding === s.name ? '' : s.name; name = value = ''; }}>Add</button>{/if}</h3>
				{#each s.rows.slice(0, mostRows) as p (p.key)}
					<FieldRow place={p} name={p.name || (p.part === 'body' ? 'body' : p.part === 'json' ? '$' : '')} changed={isChanged(p)} refused={tab.refused} set={(text) => set(p, text)} remove={p.part === 'json' && p.name === '$' ? undefined : () => tab.apply({ op: 'remove', part: p.part, ...(p.name && { name: p.name }), ...(p.part !== 'body' && { index: p.index }) })} />
				{/each}
				{#if s.rows.length > mostRows}<p class="text-muted-foreground py-1">{s.rows.length - mostRows} more: they are in Raw.</p>{/if}
				{#if adding === s.name}
					<form class="grid grid-cols-[minmax(110px,26%)_minmax(0,1fr)_auto] items-center gap-1.5 py-1" onsubmit={(e) => { e.preventDefault(); add(s.part); }}>
						<input bind:value={name} {@attach (input) => input.focus()} placeholder={s.part === 'json' ? 'user.role' : 'Name'} aria-label="Name to add" spellcheck="false" autocomplete="off" class="bg-muted h-7 min-w-0 rounded-md px-1.5 font-mono text-xs outline-none" />
						<input bind:value placeholder="Value" aria-label="Value to add" spellcheck="false" autocomplete="off" class="bg-muted h-7 min-w-0 rounded-md px-1.5 font-mono text-xs outline-none" />
						<Button type="submit" variant="outline" size="sm">Add</Button>
					</form>
				{/if}
			{/if}
		{/each}
	</Tabs.Content>
	<Tabs.Content value="raw" class="flex min-h-0 flex-1 flex-col">
		{#if why}
			<p class="text-muted-foreground px-4 py-3">{why}</p>
		{:else}
			<textarea bind:this={area} oninput={() => tab.write(fromLineEnds(area!.value, listing))} onkeydown={key} spellcheck="false" autocomplete="off" aria-label="Raw request" title={listing ? undefined : 'Enter is CRLF, and Shift+Enter is LF alone'} class="block min-h-0 w-full flex-1 resize-none px-4 py-3 font-mono text-xs leading-[1.55] wrap-anywhere outline-none"></textarea>
			{#if wrong}
				<p class="text-wait flex h-10 shrink-0 items-center gap-3 border-t px-4">{wrong.said === undefined ? 'No Content-Length' : 'Content-Length is ' + wrong.said}, and {wrong.real} bytes follow the head.<button class="text-foreground hover:underline" onclick={() => tab.apply({ op: wrong.said === undefined ? 'add' : 'set', part: 'header', name: 'Content-Length', value: String(wrong.real) })}>Set it to {wrong.real}</button></p>
			{/if}
		{/if}
	</Tabs.Content>
</Tabs.Root>
