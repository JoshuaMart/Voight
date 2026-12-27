import { goto } from '$app/navigation';
import { activity } from './activity.svelte.js';
import { call } from './api.js';
import { held } from './held.svelte.js';
import { history, none } from './history.svelte.js';
import { repeater } from './repeater.svelte.js';
import { sitemap } from './sitemap.svelte.js';
import type { Exchange, Project, Reading, SearchResult } from './types.js';

/** Something to choose. The names of the items are all different. */
export interface Item {
	name: string;
	run: () => unknown;
	/** It closes the search itself, since it may be refused. */
	waits?: boolean;
	/** What it shows in place of its name. */
	exchange?: Exchange;
}

export interface Group {
	heading: string;
	items: Item[];
}

/** What the search of the page finds: exchanges, by the daemon, and actions, by their names. To make in a component. */
export class Palette {
	text = $state('');
	found = $state.raw<Exchange[]>([]);
	projects = $state.raw<Project[]>([]);
	/** Why another project could not open. */
	error = $state('');
	#show: (id: string) => void;
	#close: () => void;

	constructor(open: () => boolean, close: () => void, show: (id: string) => void) {
		[this.#close, this.#show] = [close, show];
		$effect(() => {
			if (!open()) return;
			this.text = '';
			this.error = '';
			call<Project[]>('projects').then((all) => (this.projects = all), () => {});
		});
		$effect(() => {
			const asked = this.asked;
			const over = new AbortController();
			const wait = setTimeout(async () => {
				try {
					const found = await this.#search(asked, over.signal);
					if (!over.signal.aborted) this.found = found;
				} catch {
					if (!over.signal.aborted) this.found = [];
				}
			}, 200);
			return () => (clearTimeout(wait), over.abort());
		});
	}

	/** What is typed, without the blanks around. */
	get asked() {
		return this.text.trim();
	}

	async #search(asked: string, signal: AbortSignal) {
		if (/^e\d+$/.test(asked)) return [(await call<Reading>('read', { id: asked, view: 'head' }, signal)).exchange];
		return asked ? (await call<SearchResult>('search', { text: asked, limit: 12 }, signal)).exchanges : [];
	}

	/** What there is to choose from, without the groups that have nothing. */
	groups = $derived.by((): Group[] => {
		const { asked } = this;
		const isID = /^e\d+$/.test(asked);
		// The answer to what was typed before stays while the next one comes, but Enter must
		// not open e1 for e12.
		const found = this.found.filter((e) => asked && (!isID || e.id === asked));
		const one = isID ? found[0] : undefined;
		const matching = (items: Item[]) => items.filter(({ name }) => name.toLowerCase().includes(asked.toLowerCase()));
		const to = (path: string, run?: () => unknown) => () => (run?.(), goto(path));
		return [
			{ heading: 'Exchanges', items: found.map((e) => ({ name: e.id, exchange: e, run: () => this.#show(e.id) })) },
			{ heading: 'Sequences', items: /^s\d+$/.test(asked) ? [{ name: `Open the sequence ${asked}`, run: to('/sequences/' + asked) }] : [] },
			{ heading: 'Repeater', items: [
				...(one ? [{ name: `Open ${one.id} in Repeater`, run: to('/repeater', () => repeater.open(one)) }] : []),
				...matching([{ name: 'New request', run: to('/repeater', () => repeater.blank()) }])
			] },
			{ heading: 'History', items: matching([
				{ name: 'Show what called back', run: to('/', () => history.set({ status: 'callback' })) },
				{ name: 'Show what was not sent', run: to('/', () => history.set({ status: 'not-sent' })) },
				{ name: 'Show all', run: to('/', () => history.set(none)) }
			]) },
			{ heading: 'Sitemap', items: matching([
				{ name: 'Show the routes never replayed', run: to('/sitemap', () => sitemap.set({ left: 'route' })) },
				{ name: 'Show the parameters never tried', run: to('/sitemap', () => sitemap.set({ left: 'parameter' })) }
			]) },
			{ heading: 'Held', items: matching([
				held.on ? { name: 'Stop holding requests', run: to('/held', () => held.stop()) } : { name: 'Hold the requests of the browser', run: to('/held', () => void held.start()) }
			]) },
			{ heading: 'Agents', items: matching(activity.agents.map(({ name }) => ({ name: `Show what ${name} does`, run: to('/agent/' + name) }))) },
			{ heading: 'Project', items: matching([{ name: 'Settings', run: to('/settings') }]) },
			{ heading: 'Projects', items: matching(this.projects.filter((p) => !p.open).map(({ name }) => ({ name: `Open the project ${name}`, waits: true, run: () => this.#open(name) }))) }
		].filter(({ items }) => items.length > 0);
	});

	choose({ run, waits }: Item) {
		if (!waits) this.#close();
		run();
	}

	async #open(name: string) {
		try {
			await call('projects/open', { name });
			this.#close();
		} catch (e) {
			this.error = (e as Error).message;
		}
	}
}
