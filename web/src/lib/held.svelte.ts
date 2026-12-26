// The requests of the browser that wait at a breakpoint. It is set as long as this page
// is open: the daemon lets everything go when the page leaves.

import { call, CallError, stream } from './api.js';
import { history } from './history.svelte.js';
import { Tab } from './repeater.svelte.js';
import type { HeldRequest, HoldEvent, HoldRequest, Left } from './types.js';

/** A request that waits, with what was changed in it. */
export interface Waiting {
	request: HeldRequest;
	tab: Tab;
	/** When it leaves by itself, on the clock of this page. */
	until: number;
	/** How long it waits in all, in milliseconds. */
	wait: number;
}

/** The last one that left. */
export interface Gone extends Left {
	request?: HeldRequest;
	/** What was written for it and came too late. */
	unsent?: Tab;
	/** Its identifiers are of this one. */
	project: string;
}

const stored = 'voight-held';

class Held {
	on = $state(false);
	when = $state.raw<HoldRequest>({});
	waiting = $state.raw<Waiting[]>([]);
	/** The one shown. The others wait as well. */
	current = $state('');
	#gone = $state.raw<Gone>();
	error = $state('');
	sending = $state(false);

	#over: AbortController | undefined;

	last = $derived(this.#gone?.project === history.project ? this.#gone : undefined);
	shown = $derived(this.waiting.find((w) => w.request.id === this.current) ?? this.waiting[0]);
	/** The first one to leave by itself. */
	first = $derived(this.waiting.reduce<Waiting | undefined>((a, b) => (a && a.until <= b.until ? a : b), undefined));

	constructor() {
		try {
			this.when = JSON.parse(sessionStorage.getItem(stored) ?? '{}');
		} catch {
			// it was written by another version
		}
	}

	/** What the page needs once it is open. */
	follow(signal: AbortSignal) {
		// A browser may keep the page and its connections for the back button.
		addEventListener('pagehide', () => this.stop(), { signal });
	}

	/** Changes what is held. What waits then leaves unchanged. */
	set(change: Partial<HoldRequest>) {
		const next = { ...this.when, ...change };
		if (JSON.stringify(next) === JSON.stringify(this.when)) return;
		this.when = next;
		sessionStorage.setItem(stored, JSON.stringify(next));
		if (this.on) this.start();
	}

	async start() {
		this.stop();
		const over = (this.#over = new AbortController());
		this.on = true;
		this.error = '';
		const project = history.project; // a hold ends with it
		const asked = Object.fromEntries(Object.entries(this.when).filter(([, value]) => value));
		let why = 'Nothing is held any more: Voight stopped, or the project changed.';
		try {
			await stream<HoldEvent>('hold', asked, (event) => this.#take(event, project), over.signal);
		} catch (e) {
			if (e instanceof CallError) why = e.message;
		}
		if (over.signal.aborted) return;
		this.stop();
		this.error = why;
	}

	stop() {
		this.#over?.abort();
		this.#over = undefined;
		this.on = false;
		this.waiting = [];
	}

	/** Lets go all that waits, unchanged, and holds what comes next. */
	pass() {
		for (const w of this.waiting) call('release', { id: w.request.id }).catch(() => {}); // it left by itself meanwhile
	}

	#take({ held, left }: HoldEvent, project: string) {
		if (held) {
			const tab = new Tab();
			tab.raw = held.request;
			tab.protocol = held.protocol;
			tab.target = `${held.scheme}://${held.host}:${held.port}`;
			tab.load().then(() => (tab.original = tab.draft));
			const until = Date.now() + Date.parse(held.until) - Date.parse(held.now);
			this.waiting = [...this.waiting, { request: held, tab, until, wait: Date.parse(held.until) - Date.parse(held.since) }];
		}
		if (left) {
			const gone = this.waiting.find((w) => w.request.id === left.id);
			this.waiting = this.waiting.filter((w) => w !== gone);
			this.#gone = { ...left, project, request: gone?.request, unsent: (left.expired || left.not_sent) && gone?.tab.dirty ? gone.tab : undefined };
		}
	}

	/** Gives what came too late for the last one, once. */
	takeUnsent() {
		const unsent = this.last?.unsent;
		if (unsent) this.#gone = { ...this.last!, unsent: undefined };
		return unsent;
	}

	/** Lets the request shown go, with its changes or as it was. */
	async release(changed: boolean) {
		const w = this.shown;
		if (!w || this.sending) return;
		this.sending = true;
		try {
			if (changed && !(await w.tab.ready())) return; // it leaves only once
			await call('release', { id: w.request.id, raw: changed && w.tab.dirty ? w.tab.raw : undefined });
		} catch (e) {
			// Of one that is gone, the event says more.
			if (e instanceof CallError && e.status === 400) w.tab.error = e.message;
		} finally {
			this.sending = false;
		}
	}
}

export const held = new Held();
