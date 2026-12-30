<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import AccountForm from '#lib/components/AccountForm.svelte';
	import RuleForm from '#lib/components/RuleForm.svelte';
	import SettingField from '#lib/components/SettingField.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { actor, date, plural, when } from '#lib/format.js';
	import { project } from '#lib/project.svelte.js';
	import { accountWords, changeWords, chrome, linesOf, listOf, rateOf, ruleWords } from '#lib/settings.js';
	import { settings } from '#lib/settings.svelte.js';
	import type { Rule } from '#lib/types.js';

	const c = $derived(settings.config);
	const proxy = $derived(settings.proxy);
	const rules = $derived(c?.rules ?? []);
	const accounts = $derived(c?.identities ?? []);
	const changes = $derived([...(c?.changes ?? []), ...settings.older]);

	// The one that is open: "new", or the name of what is changed.
	let rule = $state('');
	let account = $state(page.url.searchParams.has('account') ? 'new' : '');
	let exchange = $state(page.url.searchParams.get('account') ?? '');
	let leaving = $state(''); // what a second click removes
	let refused = $state<{ where: string; why: string }>();
	let copied = $state(false);
	let accountsAt = $state<HTMLElement>();

	// What the browser does out of the scope changes nothing in the project, so no event tells it.
	onMount(() => {
		settings.once();
		const tick = setInterval(() => settings.refresh(), 3000);
		return () => clearInterval(tick);
	});
	$effect(() => {
		if (project.version) untrack(() => settings.refresh());
	});
	$effect(() => {
		if (c && exchange) untrack(() => accountsAt?.scrollIntoView({ block: 'start' }));
	});

	// What is open or typed is for one project: another one has rules with the same numbers.
	let before = '';
	$effect(() => {
		const now = c?.project ?? '';
		untrack(() => {
			if (before && before !== now) {
				rule = leaving = '';
				refused = undefined;
				closeAccount();
			}
			before = now;
		});
	});

	const hosts = (list: string[] | null | undefined) => (list ?? []).join(', ');
	const set = (name: string, of: string) => (text: string) => settings.change({ [name]: listOf(text) }, of);
	const setRate = (of: string) => async (text: string) => {
		const rate = rateOf(text);
		return rate === undefined ? 'The rate is a number of requests per second, or nothing for no limit.' : settings.change({ rate }, of);
	};

	const setStop = (of: string) => async (text: string) =>
		/^\s*\d*\s*$/.test(text) ? settings.change({ stop_after: Number(text) }, of) : 'Give a number of failures, or nothing to never stop.';

	const setHeaders = (of: string) => (text: string) => settings.change({ headers: linesOf(text) }, of);

	async function change(where: string, request: Record<string, unknown>) {
		const why = await settings.change(request, c!.project);
		refused = why ? { where, why } : undefined;
	}

	function remove(where: string, name: string, request: Record<string, unknown>) {
		if (leaving !== name) return void (leaving = name);
		leaving = '';
		change(where, request);
	}

	function closeAccount() {
		account = exchange = '';
		if (page.url.search) goto('/settings', { replaceState: true });
	}

	const saveRule = (of: string, old?: Rule) => (r: Rule) => settings.change({ add_rules: [r], ...(old && { remove_rules: [old.id] }) }, of);
	const saveAccount = (of: string) => (r: Record<string, unknown>) => settings.change({ identities: [r] }, of);

	function download() {
		const link = document.createElement('a');
		link.href = URL.createObjectURL(new Blob([settings.certificate!.pem], { type: 'application/x-pem-file' }));
		link.download = 'voight.pem';
		link.click();
		setTimeout(() => URL.revokeObjectURL(link.href), 1000);
	}

	const command = $derived(settings.certificate?.proxy ? chrome(settings.certificate, navigator.platform.startsWith('Mac')) : '');
	async function copy() {
		await navigator.clipboard.writeText(command);
		copied = true;
		setTimeout(() => (copied = false), 1500);
	}

	const problems: Record<string, string> = { hidden: 'never decrypted, as you asked', unreadable: 'went through unread', unreachable: 'could not be reached', 'certificate-refused': 'the browser refused the certificate', 'rule-failed': 'a rule failed' };
	const row = 'grid min-h-10 grid-cols-[190px_minmax(0,1fr)] items-center border-b border-border/60 py-1 leading-5';
</script>

<svelte:window onclick={(e) => leaving && !(e.target as Element).closest('[data-remove]') && (leaving = '')} />

{#snippet title(name: string, add?: () => void)}
	<div class="flex h-9 items-center gap-2 pt-1"><h2 class="font-semibold">{name}</h2>{#if add}<Button variant="ghost" size="sm" class="text-muted-foreground ml-auto" onclick={add}>Add</Button>{/if}</div>
{/snippet}

{#snippet wrong(where: string)}{#if refused?.where === where}<p class="text-wait border-b border-border/60 py-2 pl-[190px] wrap-anywhere" role="alert">{refused.why}</p>{/if}{/snippet}

{#snippet removal(where: string, name: string, request: Record<string, unknown>)}
	<Button variant="ghost" size="sm" data-remove class={leaving === name ? 'text-fail hover:text-fail' : 'text-muted-foreground'} onclick={() => remove(where, name, request)}>{leaving === name ? `Remove ${name}?` : 'Remove'}</Button>
{/snippet}

<div class="flex h-full flex-col">
	<header class="flex h-14 shrink-0 items-center gap-3 border-b px-4"><h1 class="text-sm font-semibold">Settings</h1><span class="text-muted-foreground">of the project {c?.project ?? ''}</span></header>
	{#if settings.error && !c}<p class="text-muted-foreground px-4 py-3">{settings.error}</p>{/if}
	{#if c}
		{#key c.project}
		<div class="min-h-0 flex-1 space-y-5 overflow-y-auto px-4 pt-2 pb-8 [scrollbar-gutter:stable]">
			<section>
				{@render title('Scope')}
				<SettingField label="Allowed" value={hosts(c.allowed)} placeholder="Every host" save={set('allowed', c.project)} />
				<SettingField label="Excluded" value={hosts(c.excluded)} placeholder="None" save={set('excluded', c.project)} />
				<SettingField label="Rate for each host" value={c.rate ? String(c.rate) : ''} placeholder="No limit" save={setRate(c.project)} class="w-28" after="requests per second, except those of the browser" />
				<SettingField label="Stop a host after" value={c.stop_after ? String(c.stop_after) : ''} placeholder="Never" save={setStop(c.project)} class="w-28" after="failures in a row: no answer, or a 429, 502, 503 or 504" />
				{#if c.stopped}<p class="text-wait border-b border-border/60 py-2 pl-[190px]">Stopped now: {c.stopped.join(', ')}. <button class="hover:underline" onclick={() => change('stop', { stop_after: c.stop_after })}>Go on</button></p>{/if}
				<SettingField label="Headers added to a URL" value={(c.headers ?? []).join('\n')} placeholder="None" lines save={setHeaders(c.project)} />
				<p class="text-muted-foreground border-b border-border/60 py-2 pl-[190px]">One a line, for a request that has none of that name. <code class="font-mono text-xs">default</code> stands for those of Chrome. Raw requests and replays get none.</p>
				{#if c.kept_connections}<p class="text-wait border-b border-border/60 py-2 pl-[190px]">{plural(c.kept_connections, 'connection')} of the browser opened before a change and still follow{c.kept_connections === 1 ? 's' : ''} the old settings. Restart the browser to apply it to all.</p>{/if}
			</section>

			<section bind:this={accountsAt}>
				{@render title('Accounts', () => (account = 'new'))}
				{#if account === 'new'}<AccountForm {exchange} known={accounts.map((i) => i.name)} save={saveAccount(c.project)} close={closeAccount} />{/if}
				{#each accounts as i (i.name)}
					{#if account === i.name}<AccountForm account={i} save={saveAccount(c.project)} close={closeAccount} />
					{:else}
						<div class={row}>
							<span class="truncate" title={i.name}>{i.name}</span>
							<div class="flex min-w-0 items-center gap-1">
								<span class="mr-auto min-w-0 wrap-anywhere">{accountWords(i)}<span class="text-muted-foreground">, for {hosts(i.hosts)}</span>{#each i.warnings ?? [] as w (w)}<span class="text-wait block">{w}</span>{/each}</span>
								<Button variant="ghost" size="sm" class="text-muted-foreground" onclick={() => (account = i.name)}>Change</Button>
								{@render removal('accounts', i.name, { remove_identities: [i.name] })}
							</div>
						</div>
					{/if}
				{:else}{#if account !== 'new'}<p class="text-muted-foreground border-b border-border/60 py-2.5">None. With one, you and the agents replay a request as somebody else.</p>{/if}{/each}
				{@render wrong('accounts')}
			</section>

			<section>
				{@render title('Rules of the proxy', () => (rule = 'new'))}
				{#each rules as r (r.id)}
					{#if rule === r.id}<RuleForm rule={r} save={saveRule(c.project, r)} close={() => (rule = '')} />
					{:else}
						<div class={row}>
							<span class="text-muted-foreground">{r.id}</span>
							<div class="flex min-w-0 items-center gap-1">
								<span class="mr-auto min-w-0 wrap-anywhere">{ruleWords(r)}</span>
								<Button variant="ghost" size="sm" class="text-muted-foreground" onclick={() => (rule = r.id!)}>Change</Button>
								{@render removal('rules', r.id!, { remove_rules: [r.id] })}
							</div>
						</div>
					{/if}
				{:else}{#if rule !== 'new'}<p class="text-muted-foreground border-b border-border/60 py-2.5">None. A rule changes each request or response of the browser that matches.</p>{/if}{/each}
				{#if rule === 'new'}<RuleForm save={saveRule(c.project)} close={() => (rule = '')} />{/if}
				{@render wrong('rules')}
			</section>

			<section>
				{@render title('Proxy')}
				<div class={row}>
					<span class="text-muted-foreground">Listens on</span>
					{#if proxy?.address}<span><span class="font-mono text-xs">{proxy.address}</span><span class="text-muted-foreground">, {plural(proxy.connections, 'connection')} of the browser</span></span>
					{:else if proxy}<span class="text-wait">It does not run: start Voight without “--proxy off”.</span>{/if}
				</div>
				{#if settings.certificate}
					<div class={row}>
						<span class="text-muted-foreground">Certificate</span>
						<div class="flex min-w-0 items-center gap-3"><span class="mr-auto min-w-0 truncate" title="SHA-256 {settings.certificate.sha256}">{settings.certificate.name}<span class="text-muted-foreground">, for a browser used only for tests</span></span><Button variant="ghost" size="sm" class="text-muted-foreground" onclick={download}>Download</Button></div>
					</div>
				{/if}
				{#if command}
					<div class={row}>
						<span class="text-muted-foreground">Chrome, nothing to install</span>
						<div class="flex min-w-0 items-center gap-3"><code class="mr-auto min-w-0 truncate font-mono text-xs" title={command}>{command}</code><Button variant="ghost" size="sm" class="text-muted-foreground" onclick={copy}>{copied ? 'Copied' : 'Copy'}</Button></div>
					</div>
				{/if}
				<SettingField label="Never decrypted" value={hosts(c.never_decrypt)} placeholder="None" save={set('never_decrypt', c.project)} />
				{#if proxy?.recording?.failing}<p class="text-fail border-b border-border/60 py-2 pl-[190px]">Nothing is recorded: {proxy.recording.failing}</p>{/if}
				{#each proxy?.ignored ?? [] as h, n (h.host)}
					<div class={row}>
						<span class="text-muted-foreground">{n === 0 ? 'Out of scope, not recorded' : ''}</span>
						<div class="flex min-w-0 items-center gap-3">
							<span class="mr-auto min-w-0 truncate"><span class="font-mono text-xs">{h.host}</span><span class="text-muted-foreground">, {plural(h.connections, 'connection')}{h.excluded ? ', excluded' : ''}</span></span>
							{#if !h.excluded}<Button variant="ghost" size="sm" class="text-muted-foreground" onclick={() => change('proxy', { allowed: [...(c.allowed ?? []), h.host] })}>Add to the scope</Button>{/if}
						</div>
					</div>
				{/each}
				{#each proxy?.problems ?? [] as p, n (p.kind + ' ' + p.host)}
					<div class={row}>
						<span class="text-muted-foreground">{n === 0 ? 'Problems' : ''}</span>
						<span class="wrap-anywhere" title={date(p.last)}><span class="font-mono text-xs">{p.host}</span> <span class={p.kind === 'hidden' ? 'text-muted-foreground' : 'text-wait'}>{problems[p.kind] ?? p.kind}</span><span class="text-muted-foreground">, {plural(p.count, 'time')}{p.detail ? ', last: ' + p.detail : ''}</span></span>
					</div>
				{/each}
				{#if proxy?.not_shown}<p class="text-muted-foreground border-b border-border/60 py-2 pl-[190px]">{proxy.not_shown} more hosts or problems are not listed.</p>{/if}
				{@render wrong('proxy')}
			</section>

			<section>
				{@render title('Callbacks')}
				<div class={row}>
					<span class="text-muted-foreground">Hookd server</span>
					{#if settings.oob?.failing}<span class="text-wait wrap-anywhere">Set, but the last reading failed: {settings.oob.failing}</span>
					{:else if settings.oob?.off}<span class="wrap-anywhere">{settings.oob.off}</span>
					{:else if settings.oob}<span>Set<span class="text-muted-foreground">. “voight hookd” in a terminal tells whether it answers.</span></span>{/if}
				</div>
			</section>

			<section>
				{@render title('Changes')}
				{#each changes as change (change.id)}
					<div class={row}>
						<span class="text-muted-foreground" title={date(change.at)}>{when(change.at)} <span class="text-foreground">{actor(change.actor)}</span></span>
						<span class="wrap-anywhere">{changeWords(change)}</span>
					</div>
				{:else}<p class="text-muted-foreground border-b border-border/60 py-2.5">None yet.</p>{/each}
				{#if settings.left > 0}<Button variant="ghost" size="sm" class="text-muted-foreground mt-2 -ml-2.5" onclick={() => settings.more()}>Show older ones, {settings.left} left</Button>{/if}
			</section>
		</div>
		{/key}
	{/if}
</div>
