import { call, CallError } from './api.js';
import type { Activity as Answer, Agent, Call, Interaction } from './types.js';

/** A line of the view: a call, or a callback where it came. */
export type Line = { key: string; at: string; call: Call; callback?: undefined } | { key: string; at: string; callback: Interaction; call?: undefined };

const page = 100;
const most = 500; // of what the API gives at once

/** The exchange that a line opens. */
export function exchangeOf(line: Line): string {
	if (line.callback) return line.callback.exchange ?? '';
	const { exchanges, about } = line.call;
	return exchanges?.[0]?.id ?? (/^e\d+$/.test(about ?? '') ? about! : '');
}

/** What the agents do and did. The list is that of one agent, when its page is open. */
class Activity {
	agents = $state.raw<Agent[]>([]);
	/** Those of another agent, or of none. */
	name = $state('');
	kind = $state('');
	calls = $state.raw<Call[]>([]);
	callbacks = $state.raw<Interaction[]>([]);
	left = $state(0); // callbacks that the answer leaves out
	loaded = $state(false);
	error = $state('');
	more = $state(false);

	#before: string | undefined;
	#asked: AbortController | undefined;
	#stale = false;
	#reading = false;

	lines: Line[] = $derived.by(() => {
		const lines: Line[] = [];
		let next = 0;
		const until = (at: number) => {
			for (; next < this.callbacks.length && Date.parse(this.callbacks[next].at) >= at; next++) {
				const callback = this.callbacks[next];
				lines.push({ key: callback.id, at: callback.at, callback });
			}
		};
		for (const c of this.calls) {
			until(Date.parse(c.at));
			lines.push({ key: c.id, at: c.at, call: c });
		}
		until(-Infinity);
		return lines;
	});

	/** Shows the calls of an agent, of one kind or all, from the last one. */
	open(name: string, kind = '') {
		this.name = name;
		this.kind = kind;
		this.reset();
		this.refresh();
	}

	reset() {
		this.#asked?.abort();
		this.calls = this.callbacks = [];
		this.left = 0;
		this.loaded = this.more = false;
		this.error = '';
		this.#before = undefined;
	}

	/** Reads again what is shown: a call changes until its end. */
	async refresh() {
		this.#stale = true;
		if (this.#reading) return;
		this.#reading = true;
		while (this.#stale) {
			this.#stale = false;
			const shown = this.kind === 'callback' ? this.callbacks.length : this.calls.length;
			const limit = this.name ? Math.min(Math.max(shown, page), most) : 1;
			await this.#read({ limit }, (a) => {
				// Those older than what was read again stay as they were.
				const after = <T extends { id: string }>(all: T[], last?: T) => (last ? all.slice(all.findIndex((x) => x.id === last.id) + 1 || all.length) : []);
				const calls = after(this.calls, a.calls.at(-1));
				const since = calls.length > 0 ? Date.parse(a.calls.at(-1)!.at) : 0;
				const callbacks = this.kind === 'callback' ? after(this.callbacks, a.callbacks?.at(-1)) : since ? this.callbacks.filter((c) => Date.parse(c.at) < since) : [];
				this.calls = [...a.calls, ...calls];
				this.callbacks = [...(a.callbacks ?? []), ...callbacks];
				if (calls.length + callbacks.length === 0) this.#next(a);
			});
		}
		this.#reading = false;
	}

	/** Reads what is older. */
	async older() {
		if (!this.#before || this.#reading) return;
		this.#reading = true;
		await this.#read({ limit: page, before: this.#before }, (a) => {
			this.calls = [...this.calls, ...a.calls];
			this.callbacks = [...this.callbacks, ...(a.callbacks ?? [])];
			this.#next(a);
		});
		this.#reading = false;
		if (this.#stale) this.refresh();
	}

	#next(a: Answer) {
		this.#before = a.before;
		this.more = !!a.before;
		this.left = a.callbacks_left ?? 0;
	}

	async #read(r: { limit: number; before?: string }, take: (a: Answer) => void) {
		const asked = (this.#asked = new AbortController());
		try {
			const answer = await call<Answer>('activity', { ...r, ...(this.name && { agent: this.name, ...(this.kind && { kind: this.kind }) }) }, asked.signal);
			if (asked.signal.aborted) return;
			this.agents = answer.agents;
			if (this.name) take(answer);
			this.error = '';
			this.loaded = true;
		} catch (e) {
			if (!asked.signal.aborted && e instanceof CallError) {
				this.error = e.message;
				this.loaded = true;
			}
		}
	}
}

export const activity = new Activity();
