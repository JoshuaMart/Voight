<script lang="ts">
	import RequestEditor from './RequestEditor.svelte';
	import RequestLine, { endTyping } from './RequestLine.svelte';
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
		endTyping();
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

	const versions = { 'http/1.1': 'HTTP/1.1', h2: 'HTTP/2' } as Record<string, string>;
</script>

<svelte:window onkeydown={key} />

<div class="flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4">
	<RequestLine {tab}>
		{#snippet target(box)}<input class={[box, 'text-muted-foreground w-[210px] border-l']} value={tab.target} onchange={(e) => tab.setTarget(e.currentTarget.value)} aria-label="Target" title="Where it is sent. The Host header does not follow" spellcheck="false" autocomplete="off" />{/snippet}
	</RequestLine>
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
