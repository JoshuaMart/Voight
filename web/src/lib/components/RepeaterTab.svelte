<script lang="ts">
	import RequestEditor from './RequestEditor.svelte';
	import SendResult from './SendResult.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Select from '#lib/components/ui/select/index.js';
	import { everyone, repeater, type Tab } from '#lib/repeater.svelte.js';

	let props: { tab: Tab } = $props();
	// Always this one: a field says that it changed when it leaves the page, and the open
	// tab is then another.
	// svelte-ignore state_referenced_locally
	const tab = props.tab;

	let on = $state('response');

	async function send() {
		if (tab.sending) return;
		// What is being typed is part of the request.
		document.activeElement?.dispatchEvent(new Event('change', { bubbles: true }));
		await tab.send();
		if (tab.accounts.length > 0) on = 'accounts';
		else if (on === 'accounts') on = 'response';
	}

	function key(event: KeyboardEvent) {
		if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
			event.preventDefault();
			send();
		}
	}

	/** Gives a field back its value when what was typed is refused, or was written in another way. */
	const settle = async (input: HTMLInputElement, change: Promise<unknown> | undefined, now: () => string) => {
		await change;
		input.value = now();
	};

	const versions = { 'http/1.1': 'HTTP/1.1', h2: 'HTTP/2' } as Record<string, string>;
	const box = 'h-full min-w-0 px-2.5 font-mono text-xs outline-none';
</script>

<svelte:window onkeydown={key} />

<div class="flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4">
	<div class="focus-within:border-ring border-input flex h-8 min-w-0 flex-1 overflow-hidden rounded-lg border">
		<input class={[box, 'w-[76px] font-medium']} value={tab.draft?.method ?? ''} onchange={(e) => settle(e.currentTarget, tab.setMethod(e.currentTarget.value), () => tab.draft?.method ?? '')} aria-label="Method" spellcheck="false" autocomplete="off" />
		<input class={[box, 'text-muted-foreground w-[210px] border-l']} value={tab.target} onchange={(e) => tab.setTarget(e.currentTarget.value)} aria-label="Target" title="Where it is sent. The Host header does not follow" spellcheck="false" autocomplete="off" />
		<input class={[box, 'flex-1 border-l']} value={tab.draft?.path ?? ''} onchange={(e) => settle(e.currentTarget, tab.setPath(e.currentTarget.value), () => tab.draft?.path ?? '')} aria-label="Path" spellcheck="false" autocomplete="off" />
	</div>
	<Select.Root type="single" value={tab.protocol} onValueChange={(value) => tab.setProtocol(value)}>
		<Select.Trigger aria-label="Version">{versions[tab.protocol]}</Select.Trigger>
		<Select.Content>{#each Object.entries(versions) as [value, label] (value)}<Select.Item {value} {label} />{/each}</Select.Content>
	</Select.Root>
	{#if tab.from}
		<Select.Root type="single" value={tab.raw ? '' : tab.as} onValueChange={(value) => { tab.as = value; tab.dirty = true; repeater.save(); }} disabled={!!tab.raw}>
			<Select.Trigger aria-label="Account" title={tab.raw ? 'Raw bytes are sent as they are: write {{bob.cookie}} in them for the cookies of bob' : undefined}>{(!tab.raw && (tab.as === everyone ? 'Each account' : tab.as)) || 'Original account'}</Select.Trigger>
			<Select.Content align="end">
				<Select.Item value="" label="Original account" />
				{#each tab.identities as name (name)}<Select.Item value={name} label={name} />{/each}
				<Select.Item value="anonymous" label="anonymous" />
				{#if tab.identities.length > 0}<Select.Item value={everyone} label="Each account" />{/if}
			</Select.Content>
		</Select.Root>
	{/if}
	{#if tab.sending}<Button variant="outline" class="w-20" onclick={() => tab.sending?.abort()}>Cancel</Button>
	{:else}<Button class="w-20" onclick={send} title="⌘↵ or Ctrl+Enter">Send</Button>{/if}
</div>
<div class={['grid min-h-0 flex-1', tab.accounts.length > 0 && on === 'accounts' ? 'grid-cols-[minmax(330px,30%)_minmax(0,1fr)]' : 'grid-cols-2']}>
	<RequestEditor {tab} />
	<div class="min-h-0 min-w-0 border-l"><SendResult {tab} bind:on /></div>
</div>
