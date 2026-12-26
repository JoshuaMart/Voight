<script lang="ts">
	import '../app.css';
	import { goto } from '$app/navigation';
	import { onMount } from 'svelte';
	import Logo from '#lib/components/Logo.svelte';
	import Palette from '#lib/components/Palette.svelte';
	import Sidebar from '#lib/components/Sidebar.svelte';
	import { held } from '#lib/held.svelte.js';
	import { history } from '#lib/history.svelte.js';
	import { project } from '#lib/project.svelte.js';
	import type { LayoutProps } from './$types';

	let { children }: LayoutProps = $props();

	let searching = $state(false);
	let now = $state(Date.now());

	onMount(() => {
		const over = new AbortController();
		project.follow(over.signal);
		held.follow(over.signal);
		const tick = setInterval(() => (now = Date.now()), 1000);
		return () => (over.abort(), clearInterval(tick));
	});

	const kept = 'voight-sidebar';
	let narrow = $state(localStorage.getItem(kept) === 'narrow');
	function fold() {
		narrow = !narrow;
		localStorage.setItem(kept, narrow ? 'narrow' : 'wide');
	}

	const show = (id: string) => {
		history.select(id);
		goto('/');
	};

	function key(event: KeyboardEvent) {
		if ((event.metaKey || event.ctrlKey) && event.key === 'k') {
			event.preventDefault();
			searching = !searching;
		}
	}
</script>

<svelte:head><title>{held.waiting.length > 0 ? held.waiting.length + ' held, ' : ''}{project.name ? project.name + ', Voight' : 'Voight'}</title></svelte:head>
<svelte:window onkeydown={key} />

{#if project.trouble === 'refused'}
	<main class="grid h-full place-content-center justify-items-center gap-2 text-center">
		<Logo />
		<h1 class="text-base font-semibold">This browser has no access to Voight yet</h1>
		<p class="text-muted-foreground">Run <code class="text-foreground font-mono text-xs">voight ui</code> in a terminal: it opens this page with your token.</p>
	</main>
{:else}
	<div class={['grid h-full', narrow ? 'min-w-[940px] grid-cols-[56px_minmax(0,1fr)]' : 'min-w-[1130px] grid-cols-[248px_minmax(0,1fr)]']}>
		<Sidebar {narrow} {fold} {now} search={() => (searching = true)} />
		<main class="bg-card min-h-0 min-w-0 overflow-hidden">{@render children()}</main>
	</div>
	<Palette bind:open={searching} {show} />
{/if}
