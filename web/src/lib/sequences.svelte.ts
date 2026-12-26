import { call, CallError } from './api.js';
import { Pages, type Part } from './pages.svelte.js';
import { project } from './project.svelte.js';
import type { Played, Reading, Sequence } from './types.js';

/** The sequences of the project, and the one that is shown. */
class Sequences extends Pages<Played, { sequences: Played[]; before?: string }> {
	/** The one asked for, which may not be in the list: a plain send is not. */
	id = $state('');
	shown = $state.raw<Sequence>();
	missing = $state('');

	constructor() {
		super(100, 500);
		project.onOpen(() => this.reset());
	}

	reset() {
		this.clear();
		this.id = this.missing = '';
		this.shown = undefined;
	}

	async open(id: string) {
		if (id !== this.id) {
			this.id = id;
			this.shown = undefined;
			this.missing = '';
		}
		await this.#show();
	}

	protected ask(part: Part, signal: AbortSignal) {
		return call<{ sequences: Played[]; before?: string }>('sequences', part, signal);
	}

	protected found(answer: { sequences: Played[] }) {
		return answer.sequences;
	}

	/** The one shown changes while it runs. */
	protected beside() {
		return this.#show();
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
