import { call } from './api.js';
import { changesOf } from './change.js';
import { project } from './project.svelte.js';
import type { Excerpt, Message, Reading } from './types.js';

/** A request or a response, as far as it was read. */
export interface Read {
	message?: Message;
	head?: Excerpt;
	body?: Excerpt;
}

/** How much of a body is shown: more would slow the page down, and the CLI gives all of it. */
export const most = 1 << 18;

/** An exchange with its bytes, read again when it changes. To make in a component. */
export class Shown {
	reading = $state.raw<Reading>();
	request = $state.raw<Read>({});
	response = $state.raw<Read>({});
	/** What a replay changed in its request. */
	marks = $state.raw<string[]>([]);
	error = $state('');
	#seen = '';

	constructor(id: () => string) {
		$effect(() => {
			void project.version;
			const asked = id();
			if (!asked) return;
			const over = new AbortController();
			this.#load(asked, over.signal).catch((e) => {
				if (!over.signal.aborted) [this.error, this.reading, this.#seen] = [e.message, undefined, ''];
			});
			return () => over.abort();
		});
	}

	// The exchange at each change of the project, and its bytes only if it changed itself.
	// Its date tells it from the one that has its identifier in another project.
	async #load(asked: string, signal: AbortSignal) {
		const r = await call<Reading>('read', { id: asked }, signal);
		const now = JSON.stringify([r.exchange.id, r.exchange.at, r.exchange.outcome, r.exchange.request_size, r.exchange.response_size, r.exchange.status]);
		if (now !== this.#seen) {
			const part = (side: string, view: string) => call<Reading>('read', { id: asked, side, view, length: most }, signal);
			const side = async (name: 'request' | 'response'): Promise<Read> => {
				if (!r[name]) return {};
				const [head, body] = await Promise.all([part(name, 'head'), part(name, 'body')]);
				return { message: r[name], head: head[name]?.head, body: body[name]?.body };
			};
			const [request, response] = await Promise.all([side('request'), side('response')]);
			const all = r.exchange.base && !r.exchange.open ? await changesOf(asked, r.exchange.base).catch(() => []) : [];
			if (signal.aborted) return;
			[this.request, this.response, this.marks] = [request, response, all.flatMap((c) => (c.after ? [c.after] : []))];
			this.#seen = now;
		}
		[this.reading, this.error] = [r, ''];
	}

	/** The tabs beside the messages themselves. */
	get tabs() {
		const [r, e] = [this.reading, this.reading?.exchange];
		return [
			...(e?.base ? [{ key: 'differences', name: 'Differences', count: 0 }] : []),
			...(r?.messages ? [{ key: 'messages', name: 'Messages', count: r.messages.count }] : []),
			...(r?.hooks ? [{ key: 'callbacks', name: 'Callbacks', count: Object.values(e?.callbacks ?? {}).reduce((a, b) => a + b, 0) }] : []),
			{ key: 'notes', name: 'Notes', count: r?.notes?.length ?? 0 }
		];
	}
}
