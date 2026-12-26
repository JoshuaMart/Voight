import { call, CallError } from './api.js';
import { project } from './project.svelte.js';
import { joined } from './sitemap.js';
import type { Route, Sitemap } from './types.js';

export interface Asked {
	/** What is left: a route never replayed, a parameter, an identity, or all. "probed" has those set apart. */
	left: string;
	as: string;
	host: string;
	path: string;
}

const page = 500;
const most = 1000; // of what the API gives at once
const pause = 1500; // between two readings of a project that changes
const none: Asked = { left: '', as: '', host: '', path: '' };

/** The routes of the project, and the one that is shown. */
class Routes {
	asked = $state<Asked>({ ...none });
	routes = $state.raw<Route[]>([]);
	/** All the routes, for a merge, whatever the filter. */
	count = $state(0);
	coverage = $state.raw<Sitemap['coverage']>();
	notSent = $state(0);
	loaded = $state(false);
	error = $state('');

	/** The exchange that names the route shown. */
	id = $state('');
	shown = $state.raw<Route>();
	missing = $state('');

	#next: number | undefined;
	#search: AbortController | undefined;
	#todo = new Set<'again' | 'more'>();
	#running: Promise<void> | undefined; // one reading at a time
	#changed = false; // the project did, while something was read
	#wait: ReturnType<typeof setTimeout> | undefined;
	#last = 0;

	constructor() {
		project.onOpen(() => this.reset());
	}

	/** Starts from nothing, for another project. */
	reset() {
		clearTimeout(this.#wait);
		this.asked = { ...none };
		this.#clear();
		this.#todo.clear();
		this.#changed = false;
		this.id = this.missing = '';
		this.shown = undefined;
	}

	#clear() {
		this.#search?.abort(); // its answer is to another question
		this.routes = [];
		this.coverage = undefined;
		this.loaded = false;
		this.error = '';
		this.#next = undefined;
	}

	/** Changes the question and asks it again. */
	set(change: Partial<Asked>) {
		this.asked = { ...this.asked, ...change };
		this.#clear();
		this.refresh();
		this.#show();
	}

	#request() {
		const { left, as, host, path } = this.asked;
		return { ...(left === 'probed' ? { probed: true } : left && { not_tried: left }), ...(as && { as }), ...(host && { host }), ...(path && { path }) };
	}

	/** Reads after a change of the project, not at each one: a browser makes many. */
	follow() {
		clearTimeout(this.#wait);
		if (this.#running) this.#changed = true;
		else if (!this.loaded) this.refresh();
		else this.#wait = setTimeout(() => (this.refresh(), this.#show()), Math.max(0, this.#last + pause - Date.now()));
	}

	/** Reads again all that is listed. */
	refresh() {
		return this.#do('again');
	}

	/** Reads the routes that follow. */
	async more() {
		if (this.#next) await this.#do('more');
	}

	#do(what: 'again' | 'more') {
		this.#todo.add(what);
		return (this.#running ??= this.#run());
	}

	async #run() {
		while (this.#todo.size > 0) {
			if (this.#todo.delete('again')) await this.#read(0, Math.max(this.routes.length, page));
			else if (this.#todo.delete('more') && this.#next) await this.#read(this.#next, page);
		}
		this.#running = undefined;
		this.#last = Date.now();
		if (this.#changed) {
			this.#changed = false;
			this.follow();
		}
	}

	/** Reads so many routes, in several parts if there are more than one answer has. */
	async #read(from: number, wanted: number) {
		const search = (this.#search = new AbortController());
		let routes = from ? this.routes : [];
		try {
			for (let at: number | undefined = from, left = wanted; at !== undefined && left > 0; ) {
				const m: Sitemap = await call<Sitemap>('sitemap', { ...this.#request(), ...(at && { from: at }), limit: Math.min(left, most) }, search.signal);
				if (search.signal.aborted) return;
				routes = joined(routes, m.routes);
				left -= m.routes.length;
				at = m.next;
				if (at !== undefined && left > 0) continue;
				this.routes = routes;
				[this.count, this.coverage, this.notSent, this.#next] = [m.count, m.coverage, m.not_sent ?? 0, m.next];
				[this.error, this.loaded] = ['', true];
			}
		} catch (e) {
			if (!search.signal.aborted && e instanceof CallError) [this.error, this.loaded] = [e.message, true];
		}
	}

	async open(id: string) {
		if (id !== this.id) [this.id, this.shown, this.missing] = [id, undefined, ''];
		await this.#show();
	}

	async #show() {
		const id = this.id;
		if (!id) return;
		try {
			const { route } = await call<Sitemap>('sitemap', { id, limit: page, ...(this.asked.as && { as: this.asked.as }) });
			if (id === this.id) [this.shown, this.missing] = [route, ''];
		} catch (e) {
			if (id === this.id && e instanceof CallError) [this.shown, this.missing] = [undefined, e.message];
		}
	}

	/** Corrects the routes. Returns why it could not. */
	async correct(change: { merge?: string[]; split?: string; all?: boolean; undo?: string }): Promise<string> {
		try {
			await call<Sitemap>('sitemap', change);
		} catch (e) {
			return (e as Error).message;
		}
		await Promise.all([this.refresh(), this.#show()]);
		return '';
	}
}

export const sitemap = new Routes();
