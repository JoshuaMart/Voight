<script lang="ts">
	import { untrack } from 'svelte';
	import { escapes } from '#lib/actions.js';
	import { Button } from './ui/button/index.js';
	import * as Select from './ui/select/index.js';
	import { ruleOf } from '#lib/settings.js';
	import type { Condition, Rule } from '#lib/types.js';

	let { rule, save: saved, close }: { rule?: Rule; save: (r: Rule) => Promise<string>; close: () => void } = $props();

	// What it changes stays the same, whatever the page then shows.
	const [given, save] = untrack(() => [rule, saved] as const);
	let r = $state<Rule & { if: Partial<Record<Condition, string>> }>({ on: 'request', part: 'header', action: 'add', name: '', find: '', with: '', regexp: false, ...given, if: { ...given?.if } });
	let refused = $state('');
	let saving = $state(false);

	const names = { on: { request: 'Request', response: 'Response' }, part: { header: 'Header', line: 'Start line', body: 'Body' }, action: { add: 'Add', replace: 'Replace', remove: 'Remove' } } as Record<string, Record<string, string>>;

	function choose(what: 'on' | 'part' | 'action', value: string) {
		r[what] = value;
		// Nothing is added to a start line.
		if (r.part === 'line' && r.action === 'add') r.action = 'replace';
	}

	async function submit(event: SubmitEvent) {
		event.preventDefault();
		saving = true;
		refused = await save(ruleOf($state.snapshot(r)));
		saving = false;
		if (!refused) close();
	}

	const field = 'focus-visible:border-ring border-input placeholder:text-muted-foreground h-8 w-full min-w-0 rounded-lg border px-2.5 font-mono text-xs outline-none placeholder:font-sans placeholder:text-sm';
	const about: [Condition, string][] = [['host', 'Any host'], ['method', 'Any method'], ['path', 'Any path'], ['status', 'Any status'], ['type', 'Any content type']];
</script>

{#snippet choice(what: 'on' | 'part' | 'action', label: string)}
	<Select.Root type="single" value={r[what]} onValueChange={(value) => choose(what, value)}>
		<Select.Trigger aria-label={label} class="w-32">{names[what][r[what]]}</Select.Trigger>
		<Select.Content>{#each Object.entries(names[what]).filter(([value]) => what !== 'action' || value !== 'add' || r.part !== 'line') as [value, name] (value)}<Select.Item {value} label={name} />{/each}</Select.Content>
	</Select.Root>
{/snippet}

<form class="space-y-2 border-b border-border/60 py-3" onsubmit={submit} {@attach escapes(() => close())}>
	<div class="grid grid-cols-[190px_minmax(0,1fr)] items-center">
		<span class="text-muted-foreground">{given ? 'In place of ' + given.id : 'New rule'}</span>
		<div class="flex gap-2">
			{@render choice('on', 'Requests or responses')}{@render choice('action', 'What to do')}{@render choice('part', 'Where')}
			{#if r.part === 'header'}<input class={field} bind:value={r.name} placeholder="Name of the header" aria-label="Name of the header" spellcheck="false" autocomplete="off" />{/if}
		</div>
	</div>
	{#if r.action !== 'add'}
		<div class="grid grid-cols-[190px_minmax(0,1fr)] items-center">
			<label class="text-muted-foreground" for="rule-find">Text to {r.action}</label>
			<div class="flex items-center gap-3">
				<input id="rule-find" class={field} bind:value={r.find} placeholder={r.part === 'header' ? 'Its whole value' : 'A text'} spellcheck="false" autocomplete="off" />
				<label class="flex items-center gap-2 whitespace-nowrap"><input type="checkbox" class="accent-foreground" bind:checked={r.regexp} />Regular expression</label>
			</div>
		</div>
	{/if}
	{#if r.action !== 'remove'}
		<div class="grid grid-cols-[190px_minmax(0,1fr)] items-center">
			<label class="text-muted-foreground" for="rule-with">{r.action === 'add' ? (r.part === 'header' ? 'Value' : 'Text to add') : 'Replace it with'}</label>
			<input id="rule-with" class={field} bind:value={r.with} placeholder={r.regexp && r.action === 'replace' ? '$1 is the first group' : 'Nothing'} spellcheck="false" autocomplete="off" />
		</div>
	{/if}
	<div class="grid grid-cols-[190px_minmax(0,1fr)] items-center">
		<span class="text-muted-foreground">Only for</span>
		<div class="flex gap-2">
			{#each about.filter(([name]) => name !== 'status' || r.on === 'response') as [name, any] (name)}<input class={field} bind:value={r.if[name]} placeholder={any} aria-label={any.replace('Any', 'Only for the')} spellcheck="false" autocomplete="off" />{/each}
		</div>
	</div>
	<div class="flex items-center gap-2 pl-[190px]">
		<Button type="submit" disabled={saving}>{given ? 'Save the rule' : 'Add the rule'}</Button>
		<Button variant="ghost" onclick={close}>Cancel</Button>
		{#if refused}<p class="text-wait wrap-anywhere" role="alert">{refused}</p>{:else if given}<p class="text-muted-foreground">It takes a new number, and applies after the others.</p>{/if}
	</div>
</form>
