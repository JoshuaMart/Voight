<script lang="ts">
	import { page } from '$app/state';
	import ChevronsUpDown from '@lucide/svelte/icons/chevrons-up-down';
	import Hand from '@lucide/svelte/icons/hand';
	import List from '@lucide/svelte/icons/list';
	import Network from '@lucide/svelte/icons/network';
	import PanelLeft from '@lucide/svelte/icons/panel-left';
	import Repeat from '@lucide/svelte/icons/repeat-2';
	import Search from '@lucide/svelte/icons/search';
	import Settings from '@lucide/svelte/icons/settings-2';
	import Timeline from '@lucide/svelte/icons/chart-gantt';
	import type { Snippet } from 'svelte';
	import ActorMark from './ActorMark.svelte';
	import Logo from './Logo.svelte';
	import { activity } from '#lib/activity.svelte.js';
	import { actor, plural, span } from '#lib/format.js';
	import { held } from '#lib/held.svelte.js';
	import { history } from '#lib/history.svelte.js';
	import { project } from '#lib/project.svelte.js';
	import { repeater } from '#lib/repeater.svelte.js';

	let { narrow, fold, search, now }: { narrow: boolean; fold: () => void; search: () => void; now: number } = $props();

	const screens = [
		{ path: '/', name: 'History', icon: List },
		{ path: '/held', name: 'Held', icon: Hand },
		{ path: '/repeater', name: 'Repeater', icon: Repeat },
		{ path: '/sequences', name: 'Sequences', icon: Timeline },
		{ path: '/sitemap', name: 'Sitemap', icon: Network }
	];

	// Those whose calls are here, and those who sent something before calls were kept.
	const agents = $derived(
		[...new Set([...activity.agents.map((a) => a.name), ...history.agents.map(actor)])].sort().map((name) => {
			const agent = activity.agents.find((a) => a.name === name);
			const call = agent?.running?.[0];
			if (call) return { name, works: true, since: span(now - Date.parse(call.at)), doing: [call.name, call.about, call.asked].filter(Boolean).join(' ') };
			return { name, works: false, since: agent ? span(now - Date.parse(agent.last)) : '', doing: agent ? plural(agent.calls, 'call') : 'no call kept' };
		})
	);

	const left = $derived(held.first ? `${Math.ceil(Math.min(held.first.wait, Math.max(0, held.first.until - now)) / 1000)} s` : '');

	const proxy = $derived(
		project.trouble === 'silent'
			? { look: 'bg-fail', name: 'No answer', detail: 'voight serve', why: 'Voight does not answer. Start it with “voight serve”.' }
			: history.recording?.failing
				? { look: 'bg-fail', name: 'Recording stopped', detail: project.proxy ?? '', why: history.recording.failing }
				: project.proxy
					? { look: 'bg-primary', name: 'Proxy listening', detail: project.proxy, why: 'The proxy listens on ' + project.proxy }
					: { look: 'bg-input', name: 'Proxy off', detail: '', why: 'The proxy does not run' }
	);

	const entry = 'flex w-full items-center outline-none focus-visible:outline focus-visible:-outline-offset-1 focus-visible:outline-ring';
	const box = 'border-input flex w-full items-center border text-left outline-none focus-visible:border-ring';
</script>

{#snippet title(name: string)}
	{#if narrow}<hr class="mx-3 my-2.5" />{:else}<h2 class="text-muted-foreground px-4 pt-5 pb-1.5 text-[11px] font-semibold tracking-[0.09em] uppercase">{name}</h2>{/if}
{/snippet}

{#snippet link(path: string, name: string, icon: Snippet<[boolean]>, more?: Snippet)}
	{const here = $derived(page.url.pathname === path || (path !== '/' && page.url.pathname.startsWith(path + '/')))}
	<a href={path} class={[entry, narrow ? 'relative h-9 justify-center' : 'h-[34px] gap-2.5 px-4', here ? 'chosen text-foreground font-medium' : 'text-foreground/80 hover:bg-muted/50 hover:text-foreground']} aria-current={here ? 'page' : undefined} aria-label={narrow ? name : undefined} title={narrow ? name : undefined}>
		{@render icon(here)}{#if !narrow}<span class="truncate">{name}</span>{/if}{@render more?.()}
	</a>
{/snippet}

<aside class="flex min-h-0 flex-col border-r">
	{#if narrow}
		<button class={[entry, 'h-14 shrink-0 justify-center border-b']} onclick={fold} aria-label="Unfold the sidebar" title="Unfold the sidebar"><Logo /></button>
	{:else}
		<div class="flex h-14 shrink-0 items-center gap-2.5 border-b pr-2 pl-3.5">
			<Logo /><b class="flex-1 text-[15px] font-bold tracking-[0.16em]">VOIGHT</b>
			<button class="text-muted-foreground hover:text-foreground focus-visible:outline-ring grid size-8 place-items-center outline-none focus-visible:outline" onclick={fold} aria-label="Fold the sidebar" title="Fold the sidebar"><PanelLeft class="size-4" /></button>
		</div>
	{/if}

	<div class="min-h-0 flex-1 overflow-y-auto pb-3 [scrollbar-width:none]">
		{#if narrow}
			<button class={[entry, 'text-muted-foreground hover:bg-muted/50 hover:text-foreground mt-2.5 h-9 justify-center']} onclick={search} aria-label="Search, or change project" title="{project.name}, ⌘K to search or change project"><Search class="size-4" /></button>
		{:else}
			<div class="space-y-2 px-3 pt-3">
				<button class={[box, 'bg-popover hover:bg-muted gap-2 px-2.5 py-2']} onclick={search} title="Change project">
					<span class="min-w-0 flex-1"><b class="block truncate font-semibold">{project.name || 'Voight'}</b><span class="text-muted-foreground block truncate font-mono text-xs" title={project.scope}>{project.scope}</span></span>
					<ChevronsUpDown class="text-muted-foreground size-4 shrink-0" />
				</button>
				<button class={[box, 'text-muted-foreground hover:text-foreground h-[34px] gap-2 px-2.5']} onclick={search}><Search class="size-4" />Search<kbd class="bg-muted ml-auto px-1.5 font-mono text-[11px] leading-[18px]">⌘K</kbd></button>
			</div>
		{/if}

		{@render title('Traffic')}
		<nav aria-label="Traffic">
			{#each screens as s (s.path)}
				{#snippet icon(here: boolean)}<s.icon class={['size-4 shrink-0', here ? 'text-primary' : 'text-muted-foreground']} />{/snippet}
				{#snippet more()}
					{#if s.path === '/held' && held.first}
						{#if narrow}<i class="bg-wait absolute top-1.5 right-3 size-1.5" title="{held.waiting.length} held, {left}"></i>
						{:else}<span class="text-wait ml-auto font-mono text-xs">{held.waiting.length > 1 ? held.waiting.length + ' held, ' : ''}{left}</span>{/if}
					{:else if narrow}<!-- no room for the rest -->
					{:else if s.path === '/held' && held.on}<span class="text-muted-foreground ml-auto text-xs">on</span>
					{:else if s.path === '/repeater' && repeater.tabs.length > 0}<span class="bg-accent text-muted-foreground ml-auto px-1.5 font-mono text-[11px] leading-[18px]">{repeater.tabs.length}</span>{/if}
				{/snippet}
				{@render link(s.path, s.name, icon, more)}
			{/each}
		</nav>

		{@render title('Agents')}
		<nav aria-label="Agents">
			{#each agents as a (a.name)}
				{const here = $derived(page.url.pathname === '/agent/' + a.name)}
				<a href="/agent/{a.name}" class={[entry, narrow ? 'h-9 justify-center' : 'items-start! gap-2.5 px-4 py-1.5', here ? 'chosen' : 'hover:bg-muted/50']} aria-current={here ? 'page' : undefined} aria-label={narrow ? a.name : undefined} title={narrow ? `${a.name}: ${a.doing}` : undefined}>
					<span class={['grid h-[18px] w-4 shrink-0 place-items-center', a.works && 'text-primary']}><ActorMark actor={'agent:' + a.name} idle={!a.works} /></span>
					{#if !narrow}
						<span class="min-w-0 flex-1 leading-[18px]">
							<span class="flex justify-between gap-2"><span class="truncate">{a.name}</span><span class="text-muted-foreground shrink-0 text-xs">{a.since}</span></span>
							<span class={['block truncate font-mono text-xs', a.works ? 'text-foreground/80' : 'text-muted-foreground']} title={a.doing}>{a.doing}</span>
						</span>
					{/if}
				</a>
			{:else}
				{#snippet icon()}<span class="grid w-4 shrink-0 place-items-center"><ActorMark actor="agent" idle /></span>{/snippet}
				{@render link('/agent', 'Connect an agent', icon)}
			{/each}
		</nav>

		{@render title('Project')}
		<nav aria-label="Project">
			{#snippet gear(here: boolean)}<Settings class={['size-4 shrink-0', here ? 'text-primary' : 'text-muted-foreground']} />{/snippet}
			{@render link('/settings', 'Settings', gear)}
		</nav>
	</div>

	<div class={['flex shrink-0 items-center border-t', narrow ? 'h-12 justify-center' : 'gap-3 px-4 py-2.5']} title={proxy.why} role="status">
		<i class={['size-[7px] shrink-0', proxy.look]}></i>
		{#if narrow}<span class="sr-only">{proxy.why}</span>
		{:else}<span class="min-w-0 text-xs leading-[17px]"><span class={['block truncate', proxy.look === 'bg-fail' && 'text-fail']}>{proxy.name}</span>{#if proxy.detail}<span class="text-muted-foreground block truncate font-mono">{proxy.detail}</span>{/if}</span>{/if}
	</div>
</aside>
