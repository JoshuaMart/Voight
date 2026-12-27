// The open requests of the repeater. A request is an exchange with edits, which the
// daemon applies when it sends, or raw bytes that nobody touches.

import { call, CallError } from './api.js';
import { accountsOf, hostOf, loose, pathEdits } from './draft.js';
import { origin } from './format.js';
import { history } from './history.svelte.js';
import { project } from './project.svelte.js';
import type { Applied, Bytes, Draft, Edit, Exchange, Loss, Reading, Replay } from './types.js';

/** The one of [Tab.as] that sends as each account, side by side. */
export const everyone = '*';

/** How many go with anonymous, as "maxAccounts" in internal/service/replay.go. */
const most = 9;

export interface Account {
	name: string;
	id?: string;
	same?: boolean;
	marks?: string[];
	error?: string;
}

/** What is known of a send beside its exchange, which does not keep it. */
interface Said {
	as?: Applied;
	lost?: Loss[];
}

/** What a tab was before a change. */
type Before = Pick<Tab, 'edits' | 'raw' | 'protocol'>;

let made = 0;

export class Tab {
	readonly key = ++made;
	/** The exchange that it comes from, if any. */
	from = $state('');
	edits = $state.raw<Edit[]>([]);
	/** The bytes to send, once they were written by hand. The edits are then in them. */
	raw = $state.raw<Bytes>();
	protocol = $state('http/1.1');
	target = $state('');
	as = $state('');
	mode = $state<'structured' | 'raw'>('structured');
	sends = $state.raw<string[]>([]); // the last one first
	shown = $state('');
	accounts = $state.raw<Account[]>([]);
	/** It changed since it was sent. */
	dirty = $state(false);

	/** The request as it would leave now, and as it was. */
	draft = $state.raw<Draft>();
	original = $state.raw<Draft>();
	said = $state.raw<Record<string, Said>>({});
	error = $state('');
	/** Counts the edits refused: what was typed for them goes away. */
	refused = $state(0);
	sending = $state.raw<AbortController>();
	past = $state.raw<Before[]>([]);

	#last: Promise<unknown> = Promise.resolve();
	/** The last change was refused, and nobody sent the request without it yet. */
	#lacking = false;
	#typing: ReturnType<typeof setTimeout> | undefined;

	/** One change after the other: each starts from the result of the one before. */
	#queue(change: () => Promise<void>, reads = false) {
		const next = this.#last.then(change).catch((e) => {
			this.error = message(e);
			this.refused++;
			if (!reads) this.#lacking = true;
		});
		this.#last = next;
		return next;
	}

	#ask(next: Partial<Before> = {}, edits: Edit[] = []): Promise<Draft> {
		const { raw, protocol, edits: all } = { raw: this.raw, protocol: this.protocol, edits: this.edits, ...next };
		const target = this.target;
		if (raw) return call<Draft>('draft', { raw, from: this.protocol, protocol, edits, target });
		return call<Draft>('draft', { id: this.from, protocol, edits: [...all, ...edits], target });
	}

	/** Asks again when bytes were typed meanwhile: the answer is about those before. */
	async #latest(next: Partial<Before> = {}, edits: Edit[] = []): Promise<Draft> {
		for (;;) {
			const { raw } = this;
			const draft = await this.#ask(next, edits);
			if (raw === this.raw) return draft;
		}
	}

	/** What is typed from now on is another change. */
	#typed() {
		clearTimeout(this.#typing);
		this.#typing = undefined;
	}

	#keep() {
		this.#typed();
		this.past = [...this.past.slice(-99), { edits: this.edits, raw: this.raw, protocol: this.protocol }];
		this.dirty = true;
		this.#lacking = false;
	}

	/** Waits for the changes asked so far. */
	async settled() {
		if (this.#typing) {
			this.#typed();
			this.load();
		}
		await this.#last;
	}

	/**
	 * Waits for the changes asked so far, and reports whether the request is the one that
	 * was asked for. When the last change was refused, it has to be sent a second time.
	 */
	async ready() {
		await this.settled();
		if (!this.#lacking) return true;
		this.#lacking = false;
		this.error = `Not sent, since this change was refused: ${this.error}. Send again to do without it.`;
		return false;
	}

	/** Reads the request again, and the original the first time. */
	load() {
		return this.#queue(async () => {
			this.draft = await this.#ask();
			if (this.from && !this.original) this.original = await call<Draft>('draft', { id: this.from });
			this.error = '';
		}, true);
	}

	/** Applies edits, or none of them. */
	apply(...edits: Edit[]) {
		return this.#change(() => edits);
	}

	/** Applies edits that depend on the changes still waiting. */
	#change(make: () => Edit[]) {
		return this.#queue(async () => {
			const edits = make();
			if (edits.length === 0) return;
			const draft = await this.#latest({}, edits);
			this.#keep();
			if (this.raw) this.raw = draft.request;
			else this.edits = [...this.edits, ...edits];
			this.draft = draft;
			this.error = '';
			repeater.save();
		});
	}

	setMethod(method: string) {
		const value = loose(method.trim());
		return this.#change(() => (value === this.draft?.method ? [] : [{ op: 'set', part: 'method', value }]));
	}

	setPath(path: string) {
		return this.#change(() => pathEdits(this.draft?.path ?? '', path));
	}

	/** Takes the bytes written by hand. */
	write(text: string) {
		if (this.raw?.text === text) return;
		if (!this.#typing) this.#keep(); // once for what is typed in one go
		this.raw = { text };
		this.edits = [];
		this.dirty = true;
		clearTimeout(this.#typing);
		this.#typing = setTimeout(() => {
			this.#typing = undefined;
			this.load();
			repeater.save();
		}, 300);
	}

	setProtocol(protocol: string) {
		if (protocol === this.protocol) return;
		return this.#queue(async () => {
			const draft = await this.#latest({ protocol });
			this.#keep();
			if (this.raw) this.raw = draft.request;
			this.protocol = protocol;
			this.draft = draft;
			this.error = '';
			repeater.save();
		});
	}

	setTarget(target: string) {
		this.target = target.trim();
		this.dirty = true;
		repeater.save();
	}

	undo() {
		return this.#queue(async () => {
			const before = this.past.at(-1);
			if (!before) return;
			Object.assign(this, before);
			this.#typed();
			this.dirty = true;
			this.#lacking = false;
			this.past = this.past.slice(0, -1);
			this.draft = await this.#ask();
			this.error = '';
			repeater.save();
		});
	}

	/** The accounts that it can be sent as. */
	get identities() {
		return accountsOf(project.identities, hostOf(this.target));
	}

	async send() {
		if (this.sending) return;
		const over = (this.sending = new AbortController());
		let unsent = false;
		try {
			if (!(await this.ready()) || (this.error && !this.draft)) return;
			this.error = '';
			const left = this.as === everyone && !this.raw ? this.identities.slice(most) : [];
			unsent = this.dirty;
			this.dirty = false; // what changes from now on is for the next send
			const answer = await this.#leave(over.signal);
			const all = answer.accounts ?? [{ name: '', replay: answer }];
			const ids: string[] = [];
			for (const { replay, error } of all) {
				const found = replay?.exchanges?.map((e) => e.id) ?? error?.exchanges ?? [];
				if (replay && found[0]) this.said = { ...this.said, [found[0]]: { as: replay.as, lost: replay.lost } };
				ids.push(...found);
			}
			if (ids.length === 0) {
				const end = answer.connections?.[0];
				this.error = `No request was found in these bytes. The connection ended: ${end?.error || end?.outcome || 'without an answer'}`;
			}
			this.accounts = (answer.accounts ?? []).map(({ name, replay, error }) => ({
				name,
				id: replay?.exchanges?.[0]?.id ?? error?.exchanges?.[0],
				same: replay?.comparison && !!replay.comparison.same_body,
				marks: replay?.comparison?.body?.flatMap((d) => (d.after ? [d.after] : [])),
				error: error?.message
			}));
			if (left.length > 0) this.error = `Not sent as ${left.join(', ')}: ${most + 1} accounts at most go together. Choose one to send as it.`;
			this.#sent(ids);
		} catch (e) {
			this.dirty ||= unsent;
			const recorded = e instanceof CallError ? e.exchanges : [];
			// An exchange that did not leave says why itself.
			this.error = over.signal.aborted ? 'Cancelled. What had left is in the history.' : recorded.length > 0 ? '' : message(e);
			this.#sent(recorded);
		} finally {
			this.sending = undefined;
			repeater.save();
		}
	}

	#sent(ids: string[]) {
		if (ids.length === 0) return;
		this.sends = [...ids.toReversed(), ...this.sends];
		this.shown = ids[0];
		// The next sends of a request written by hand are linked to the first one.
		if (!this.from) this.from = ids[0];
	}

	#leave(signal: AbortSignal): Promise<Replay> {
		const { raw, protocol, target } = this;
		if (raw && !this.from) return call<Replay>('send', { raw, protocol, target }, signal);
		if (raw) return call<Replay>('replay', { id: this.from, raw, protocol, target }, signal);
		const as = this.as === everyone ? [...this.identities.slice(0, most), 'anonymous'] : this.as ? [this.as] : [];
		return call<Replay>('replay', { id: this.from, edits: this.edits, protocol, target, as }, signal);
	}
}

const message = (e: unknown) => (e as Error).message.replace(/^not sent: /, '').replace(/^edit \d+: /, '');

const kept = ['from', 'edits', 'raw', 'protocol', 'target', 'as', 'mode', 'sends', 'shown', 'accounts', 'dirty', 'said'] as const;

class Repeater {
	tabs = $state.raw<Tab[]>([]);
	current = $state.raw<Tab>();
	#project = '';

	constructor() {
		project.onOpen((name) => this.load(name));
	}

	/** Shows the requests that were open in a project. They last as long as the tab of the browser. */
	load(project: string) {
		if (project === this.#project) return;
		this.#project = project;
		this.tabs = [];
		this.current = undefined;
		try {
			const { tabs, at } = JSON.parse(sessionStorage.getItem(this.#place) ?? '{"tabs":[],"at":0}');
			this.tabs = tabs.map((t: Partial<Tab>) => Object.assign(new Tab(), t));
			for (const tab of this.tabs) tab.load();
			this.current = this.tabs[at];
		} catch {
			// it was written by another version
		}
	}

	get #place() {
		return 'voight-repeater ' + this.#project;
	}

	save() {
		const tabs = this.tabs.map((t) => Object.fromEntries(kept.map((k) => [k, t[k]])));
		try {
			sessionStorage.setItem(this.#place, JSON.stringify({ tabs, at: this.tabs.indexOf(this.current!) }));
		} catch {
			// too large for the browser: they last until the page is reloaded
		}
	}

	show(tab: Tab) {
		this.current = tab;
		this.save();
	}

	#add(tab: Tab) {
		this.tabs = [...this.tabs, tab];
		tab.load();
		this.show(tab);
		return tab;
	}

	/** Opens the request of an exchange, or the tab that already has it as it was. */
	open(e: Exchange, as = '') {
		const [protocol, target] = [e.protocol || 'http/1.1', origin(e)];
		// One that was changed and sent is no longer the request of the exchange.
		const known = this.tabs.find((t) => t.from === e.id && !t.dirty && !t.raw && t.edits.length === 0 && t.as === as && t.protocol === protocol && t.target === target);
		if (known) {
			this.show(known);
			return known;
		}
		const tab = new Tab();
		tab.from = tab.shown = e.id;
		tab.protocol = protocol;
		tab.target = target;
		tab.as = as;
		return this.#add(tab);
	}

	/** Takes a request written elsewhere, for the exchange that left in its place. */
	take(tab: Tab, id = '') {
		tab.from = tab.shown = id;
		this.#add(tab);
	}

	async openID(id: string, as = '') {
		return this.open((await call<Reading>('read', { id, view: 'head' })).exchange, as);
	}

	/** Opens a request to write by hand, to the last target. */
	blank() {
		const tab = new Tab();
		const last = history.all[0];
		tab.target = this.current?.target || (last ? origin(last) : 'https://example.test');
		tab.raw = { text: `GET / HTTP/1.1\r\nHost: ${tab.target.replace(/^\w+:\/\//, '')}\r\n\r\n` };
		tab.mode = 'raw';
		return this.#add(tab);
	}

	close(tab: Tab) {
		const at = this.tabs.indexOf(tab);
		tab.sending?.abort();
		this.tabs = this.tabs.filter((t) => t !== tab);
		if (this.current === tab) {
			this.current = undefined;
			const next = this.tabs[Math.min(at, this.tabs.length - 1)];
			if (next) this.show(next);
		}
		this.save();
	}

	/** The name of a tab: the end of its path. */
	name(tab: Tab) {
		const path = tab.draft?.path ?? '';
		return path.split('?')[0].split('/').slice(-2).join('/') || path || 'new';
	}
}

export const repeater = new Repeater();
