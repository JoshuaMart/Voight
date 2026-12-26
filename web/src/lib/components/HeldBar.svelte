<script lang="ts">
	import RequestLine, { endTyping } from './RequestLine.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { held, type Waiting } from '#lib/held.svelte.js';

	let { now, ...props }: { waiting: Waiting; now: number } = $props();
	// Always this one: a field says that it changed when it leaves the page, and the
	// request shown is then another.
	// svelte-ignore state_referenced_locally
	const { tab, until, wait } = props.waiting;

	const left = $derived(Math.min(wait, Math.max(0, until - now)));

	async function send() {
		endTyping();
		await held.release(true);
	}

	function key(event: KeyboardEvent) {
		// A key kept down would send the next request too.
		if ((event.metaKey || event.ctrlKey) && event.key === 'Enter' && !event.repeat) {
			event.preventDefault();
			send();
		}
	}
</script>

<svelte:window onkeydown={key} />

<div class="relative flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4 whitespace-nowrap">
	<RequestLine {tab}>
		{#snippet target()}<span class="text-muted-foreground flex max-w-[240px] items-center border-l px-2.5 font-mono text-xs"><span class="truncate" title={tab.target}>{tab.target}</span></span>{/snippet}
	</RequestLine>
	<span class="text-muted-foreground pl-2">leaves unchanged in <b class="text-wait inline-block w-9 text-right font-medium tabular-nums">{Math.ceil(left / 1000)} s</b></span>
	<Button variant="outline" onclick={() => held.release(false)} disabled={held.sending}>Send unchanged</Button>
	<Button class="w-20" onclick={send} disabled={held.sending} title="⌘↵ or Ctrl+Enter">Send</Button>
	<i class="bg-wait absolute -bottom-px left-0 h-px" style:width="{(left / wait) * 100}%"></i>
</div>
