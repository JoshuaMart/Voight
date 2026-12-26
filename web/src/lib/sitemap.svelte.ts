import { call, CallError } from './api.js';
import type { Route, Sitemap } from './types.js';

export interface Asked {
	/** What is left: a route never replayed, a parameter, an identity, or all. */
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
	#turn = 0; // an answer to an older question is dropped
	#wait: ReturnType<typeof setTimeout> | undefined;
	#last = 0;

	reset() {
		clearTimeout(this.#wait);
		this.asked = { ...none };
		this.#clear();
		this.id = this.missing = '';
		this.shown = undefined;
	}

	#clear() {
		this.#turn++;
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
		return { ...(left && { not_tried: left }), ...(as && { as }), ...(host && { host }), ...(path && { path }) };
	}

	/** Reads again after a change of the project, not at each one: a browser makes many. */
	follow() {
		clearTimeout(this.#wait);
		this.#wait = setTimeout(() => (this.refresh(), this.#show()), Math.max(0, this.#last + pause - Date.now()));
	}

	async refresh() {
		this.#last = Date.now();
		const turn = ++this.#turn;
		await this.#read(turn, { ...this.#request(), limit: Math.min(Math.max(this.routes.length, page), most) }, (m) => (this.routes = m.routes));
	}

	async more() {
		if (!this.#next) return;
		const from = this.#next;
		this.#next = undefined;
		await this.#read(++this.#turn, { ...this.#request(), from, limit: page }, (m) => (this.routes = [...this.routes, ...m.routes]));
	}

	async #read(turn: number, request: object, take: (m: Sitemap) => void) {
		try {
			const m = await call<Sitemap>('sitemap', request);
			if (turn !== this.#turn) return;
			take(m);
			[this.count, this.coverage, this.notSent, this.#next] = [m.count, m.coverage, m.not_sent ?? 0, m.next];
			[this.error, this.loaded] = ['', true];
		} catch (e) {
			if (turn === this.#turn && e instanceof CallError) [this.error, this.loaded] = [e.message, true];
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
