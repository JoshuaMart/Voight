<script lang="ts">
	import { untrack } from 'svelte';
	import { escapes } from '#lib/actions.js';
	import { Button } from './ui/button/index.js';
	import { call } from '#lib/api.js';
	import { linesOf, listOf, partsOf, takable, type Part } from '#lib/settings.js';
	import type { Draft, Identity, Reading } from '#lib/types.js';

	let { account, exchange = '', known = [], save: saved, close }: { account?: Identity; exchange?: string; known?: string[]; save: (r: Record<string, unknown>) => Promise<string>; close: () => void } = $props();

	const [given, save] = untrack(() => [account, saved] as const);
	const hostsNow = (given?.hosts ?? []).join(', ');
	let name = $state(given?.name ?? '');
	let from = $state(untrack(() => exchange));
	let hosts = $state(hostsNow);
	let others = $state('');
	let typed = $state({ cookies: '', headers: '', tokens: '' });
	let removed = $state<string[]>([]);

	let parts = $state.raw<Part[]>([]);
	let taken = $state<string[]>([]);
	let host = $state('');
	let unread = $state('');

	let refused = $state('');
	let saving = $state(false);

	$effect(() => {
		const id = from.trim();
		[parts, taken, host, unread] = [[], [], '', ''];
		if (!/^e\d+$/.test(id)) return;
		const over = new AbortController();
		const wait = setTimeout(async () => {
			try {
				const [draft, reading] = await Promise.all([call<Draft>('draft', { id }, over.signal), call<Reading>('read', { id, side: 'response', view: 'head' }, over.signal)]);
				parts = takable(draft.fields ?? [], reading.response?.head?.content?.text ?? '');
				taken = parts.filter((p) => p.likely).map((p) => p.take);
				host = reading.exchange.host;
			} catch (e) {
				if (!over.signal.aborted) unread = (e as Error).message;
			}
		}, 200);
		return () => (clearTimeout(wait), over.abort());
	});

	const toggle = (list: string[], key: string) => (list.includes(key) ? list.filter((k) => k !== key) : [...list, key]);

	async function submit(event: SubmitEvent) {
		event.preventDefault();
		// The API would put the values of this one in the place of those it has.
		if (!given && known.includes(name.trim())) return void (refused = `${name.trim()} is an account already. Choose another name, or change that one.`);
		const take = [...taken, ...listOf(others)];
		const request: Record<string, unknown> = { name: name.trim() };
		if (hosts.trim() !== hostsNow) request.hosts = listOf(hosts);
		if (take.length) [request.from, request.take] = [from.trim(), take];
		if (removed.length) request.remove = removed;
		for (const kind of ['cookies', 'headers', 'tokens'] as const) if (linesOf(typed[kind]).length) request[kind] = linesOf(typed[kind]);
		saving = true;
		refused = await save(request);
		saving = false;
		if (!refused) close();
	}

	const row = 'grid grid-cols-[190px_minmax(0,1fr)] items-start';
	const label = 'text-muted-foreground leading-8';
	const field = 'focus-visible:border-ring border-input placeholder:text-muted-foreground h-8 w-full min-w-0 rounded-lg border px-2.5 font-mono text-xs outline-none placeholder:font-sans placeholder:text-sm';
</script>

<form class="space-y-2 border-b border-border/60 py-3" onsubmit={submit} {@attach escapes(() => close())}>
	{#if given}
		<div class={row}>
			<span class={label}>{given.name} has</span>
			<div class="flex min-h-8 flex-wrap items-center gap-x-5 gap-y-1">
				{#each partsOf(given) as p (p.key)}<label class="flex items-center gap-2"><input type="checkbox" class="accent-foreground" checked={!removed.includes(p.key)} onchange={() => (removed = toggle(removed, p.key))} />{p.text}</label>{/each}
			</div>
		</div>
	{:else}
		<div class={row}>
			<label class={label} for="account-name">Name</label>
			<input id="account-name" class={[field, 'max-w-72']} bind:value={name} placeholder="bob" spellcheck="false" autocomplete="off" {@attach (input) => untrack(() => input.focus({ preventScroll: true }))} />
		</div>
	{/if}
	<div class={row}>
		<label class={label} for="account-from">{given ? 'Renew from an exchange' : 'From an exchange'}</label>
		<div>
			<input id="account-from" class={[field, 'max-w-72']} bind:value={from} placeholder="e12, where it is signed in" spellcheck="false" autocomplete="off" />
			{#if unread}<p class="text-wait mt-1">{unread}</p>{/if}
			{#if host}
				<div class="flex min-h-8 flex-wrap items-center gap-x-5 gap-y-1 pt-1">
					{#each parts as p (p.take)}<label class="flex items-center gap-2"><input type="checkbox" class="accent-foreground" checked={taken.includes(p.take)} onchange={() => (taken = toggle(taken, p.take))} />{p.text}</label>
					{:else}<span class="text-muted-foreground">It has no cookie and no header that tells an account.</span>{/each}
				</div>
				<input class={[field, 'mt-1']} bind:value={others} placeholder="Others: json.access_token in the answer, request-json.csrf, form.csrf, query.key" aria-label="Others to take" spellcheck="false" autocomplete="off" />
			{/if}
		</div>
	</div>
	<div class={row}>
		<span class={label}>Or typed, one a line</span>
		<div class="grid grid-cols-3 gap-2">
			{#each [['cookies', 'Cookies: session=value'], ['headers', 'Headers: X-Api-Key: value'], ['tokens', 'Tokens: csrf=value']] as const as [kind, example] (kind)}
				<textarea class={[field, 'h-16 resize-y py-1.5 leading-5']} bind:value={typed[kind]} placeholder={example} aria-label={kind} spellcheck="false" autocomplete="off"></textarea>
			{/each}
		</div>
	</div>
	<div class={row}>
		<label class={label} for="account-hosts">Goes only to</label>
		<input id="account-hosts" class={field} bind:value={hosts} placeholder={host || 'Hosts, such as lab.test, *.lab.test'} spellcheck="false" autocomplete="off" />
	</div>
	<div class="flex items-center gap-2 pl-[190px]">
		<Button type="submit" disabled={saving}>{given ? 'Save the account' : 'Add the account'}</Button>
		<Button variant="ghost" onclick={close}>Cancel</Button>
		{#if refused}<p class="text-wait wrap-anywhere" role="alert">{refused}</p>{/if}
	</div>
</form>
