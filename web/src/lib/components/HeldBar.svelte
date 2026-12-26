<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import { held, type Waiting } from '#lib/held.svelte.js';

	let { now, ...props }: { waiting: Waiting; now: number } = $props();
	// Always this one: a field says that it changed when it leaves the page, and the
	// request shown is then another.
	// svelte-ignore state_referenced_locally
	const { tab, until, wait } = props.waiting;

	const left = $derived(Math.min(wait, Math.max(0, until - now)));

	async function send() {
		// What is being typed is part of the request.
		document.activeElement?.dispatchEvent(new Event('change', { bubbles: true }));
		await held.release(true);
	}

	function key(event: KeyboardEvent) {
		// A key kept down would send the next request too.
		if ((event.metaKey || event.ctrlKey) && event.key === 'Enter' && !event.repeat) {
			event.preventDefault();
			send();
		}
	}

	const settle = async (input: HTMLInputElement, change: Promise<unknown>, value: () => string) => {
		await change;
		input.value = value();
	};

	const target = tab.target.replace(/^(http:.*):80$|^(https:.*):443$/, '$1$2');
	const box = 'h-full min-w-0 px-2.5 font-mono text-xs outline-none';
</script>

<svelte:window onkeydown={key} />

<div class="relative flex h-[52px] shrink-0 items-center gap-2 border-b pr-3 pl-4 whitespace-nowrap">
	<div class="focus-within:border-ring border-input flex h-8 min-w-0 flex-1 overflow-hidden rounded-lg border">
		<input class={[box, 'w-[76px] font-medium']} value={tab.draft?.method ?? ''} onchange={(e) => settle(e.currentTarget, tab.setMethod(e.currentTarget.value), () => tab.draft?.method ?? '')} aria-label="Method" spellcheck="false" autocomplete="off" />
		<span class="text-muted-foreground flex max-w-[240px] items-center border-l px-2.5 font-mono text-xs"><span class="truncate" title={target}>{target}</span></span>
		<input class={[box, 'flex-1 border-l']} value={tab.draft?.path ?? ''} onchange={(e) => settle(e.currentTarget, tab.setPath(e.currentTarget.value), () => tab.draft?.path ?? '')} aria-label="Path" spellcheck="false" autocomplete="off" />
	</div>
	<span class="text-muted-foreground pl-2">leaves unchanged in <b class="text-wait inline-block w-9 text-right font-medium tabular-nums">{Math.ceil(left / 1000)} s</b></span>
	<Button variant="outline" onclick={() => held.release(false)} disabled={held.sending}>Send unchanged</Button>
	<Button class="w-20" onclick={send} disabled={held.sending} title="⌘↵ or Ctrl+Enter">Send</Button>
	<i class="bg-wait absolute -bottom-px left-0 h-px" style:width="{(left / wait) * 100}%"></i>
</div>
