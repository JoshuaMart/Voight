import { call, CallError } from './api.js';
import type { Played, Reading, Sequence } from './types.js';

const page = 100;
const most = 500; // of what the API gives at once

/** The sequences of the project, and the one that is shown. */
class Sequences {
	all = $state.raw<Played[]>([]);
	loaded = $state(false);
	error = $state('');
	/** The one asked for, which may not be in the list: a plain send is not. */
	id = $state('');
	shown = $state.raw<Sequence>();
	missing = $state('');

	#before: string | undefined;
	#stale = false;
	#reading = false;

	reset() {
		this.all = [];
		this.loaded = false;
		this.error = this.id = this.missing = '';
		this.shown = undefined;
		this.#before = undefined;
	}

	async open(id: string) {
		if (id !== this.id) {
			this.id = id;
			this.shown = undefined;
			this.missing = '';
		}
		await this.#show();
	}

	/** Reads again the list, and what is shown while it runs. */
	async refresh() {
		this.#stale = true;
		if (this.#reading) return;
		this.#reading = true;
		while (this.#stale) {
			this.#stale = false;
			await this.#read({ limit: Math.min(Math.max(this.all.length, page), most) }, (found, before) => {
				const last = found.at(-1);
				const rest = before && last ? this.all.slice(this.all.findIndex((s) => s.id === last.id) + 1 || this.all.length) : [];
				this.all = [...found, ...rest];
				if (rest.length === 0) this.#before = before;
			});
			await this.#show();
		}
		this.#reading = false;
	}

	async older() {
		if (!this.#before || this.#reading) return;
		this.#reading = true;
		await this.#read({ limit: page, before: this.#before }, (found, before) => {
			this.all = [...this.all, ...found];
			this.#before = before;
		});
		this.#reading = false;
		if (this.#stale) this.refresh();
	}

	async #read(r: { limit: number; before?: string }, take: (found: Played[], before?: string) => void) {
		try {
			const answer = await call<{ sequences: Played[]; before?: string }>('sequences', r);
			take(answer.sequences, answer.before);
			this.error = '';
			this.loaded = true;
		} catch (e) {
			if (e instanceof CallError) [this.error, this.loaded] = [e.message, true];
		}
	}

	async #show() {
		const id = this.id;
		// One that is over changes only by its callbacks and its tags.
		if (!id) return;
		try {
			const { sequence } = await call<Reading>('read', { id });
			if (id === this.id) [this.shown, this.missing] = [sequence, ''];
		} catch (e) {
			if (id === this.id && e instanceof CallError) this.missing = e.message;
		}
	}
}

export const sequences = new Sequences();
