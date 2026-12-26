import { CallError } from './api.js';

/** What is asked of a list: so many, from the first one or from those older than one. */
export interface Part {
	limit: number;
	before?: string;
}

/** Those of a list that follow the last one read again: they stay as they were. */
export const after = <T extends { id: string }>(all: T[], last?: T) => (last ? all.slice(all.findIndex((x) => x.id === last.id) + 1 || all.length) : []);

/** A list that is read by pages, the last ones first, and again when the project changes. */
export abstract class Pages<T extends { id: string }, Answer extends { before?: string }> {
	all = $state.raw<T[]>([]);
	loaded = $state(false);
	error = $state('');

	#page: number;
	#most: number;
	#before: string | undefined; // where to read on
	#asked: AbortController | undefined;
	#stale = false;
	#reading = false;

	/** most is what the API gives at once. */
	constructor(page: number, most: number) {
		[this.#page, this.#most] = [page, most];
	}

	protected abstract ask(part: Part, signal: AbortSignal): Promise<Answer>;

	/** Takes what comes with those found, and gives them. */
	protected abstract found(answer: Answer, part: Part): T[];

	/** What is read again after the list. */
	protected async beside() {}

	/** Starts from nothing. An answer on its way is to another question. */
	protected clear() {
		this.#asked?.abort();
		this.all = [];
		this.loaded = false;
		this.error = '';
		this.#before = undefined;
	}

	/** Reads again what is shown. What changes meanwhile is read once more. */
	async refresh() {
		this.#stale = true;
		if (this.#reading) return;
		this.#reading = true;
		while (this.#stale) {
			this.#stale = false;
			await this.#read({ limit: Math.min(Math.max(this.all.length, this.#page), this.#most) }, (found, before) => {
				const rest = before ? after(this.all, found.at(-1)) : [];
				this.all = [...found, ...rest];
				if (rest.length === 0) this.#before = before;
			});
			await this.beside();
		}
		this.#reading = false;
	}

	/** Reads what is older. */
	async older() {
		if (!this.#before || this.#reading) return;
		this.#reading = true;
		await this.#read({ limit: this.#page, before: this.#before }, (found, before) => {
			this.all = [...this.all, ...found];
			this.#before = before;
		});
		this.#reading = false;
		if (this.#stale) this.refresh();
	}

	async #read(part: Part, take: (found: T[], before?: string) => void) {
		const asked = (this.#asked = new AbortController());
		try {
			const answer = await this.ask(part, asked.signal);
			if (asked.signal.aborted) return;
			take(this.found(answer, part), answer.before);
			this.error = '';
			this.loaded = true;
		} catch (e) {
			if (!asked.signal.aborted && e instanceof CallError) [this.error, this.loaded] = [e.message, true];
		}
	}
}
