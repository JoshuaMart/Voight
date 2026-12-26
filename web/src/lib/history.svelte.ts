import { call, CallError, isRefused, watch } from './api.js';
import { forget } from './change.js';
import { sitemap } from './sitemap.svelte.js';
import type { Configuration, Exchange, Identity, SearchRequest, SearchResult } from './types.js';

export interface Filter {
	actor: string;
	host: string;
	status: string;
	text: string;
	/** An exchange whose route is shown. */
	route: string;
	/** The account that the requests were made as. */
	as: string;
}

/** A line of the list: an exchange, or a sequence of several. */
export type Row =
	| { kind: 'exchange'; key: string; exchange: Exchange; inside: boolean }
	| { kind: 'sequence'; key: string; exchanges: Exchange[]; open: boolean };

const page = 200;
const most = 1000; // of what the API gives at once
export const none: Filter = { actor: '', host: '', status: '', text: '', route: '', as: '' };

function request(f: Filter): SearchRequest {
	const r: SearchRequest = {};
	if (f.actor) r.actor = f.actor;
	if (f.host) r.host = f.host;
	if (f.text) r.text = f.text;
	if (f.route) r.route = f.route;
	if (f.as) r.as = f.as;
	if (f.status === 'not-sent') r.not_sent = true;
	else if (f.status === 'callback') r.callback = true;
	else if (f.status) r.status = [f.status];
	return r;
}

/** Waits until the page is seen, or closes. */
const seen = (signal: AbortSignal) =>
	new Promise<void>((done) => {
		if (!document.hidden || signal.aborted) return done();
		const over = new AbortController();
		const look = () => (document.hidden && !signal.aborted) || (over.abort(), done());
		document.addEventListener('visibilitychange', look, { signal: over.signal });
		signal.addEventListener('abort', look, { signal: over.signal });
	});

class History {
	project = $state('');
	scope = $state('');
	identities = $state.raw<Identity[]>([]);
	/** Why nothing is shown: no token, or no daemon. */
	trouble = $state<'' | 'refused' | 'silent'>('');
	error = $state('');
	loaded = $state(false);

	filter = $state<Filter>({ ...none });
	exchanges = $state.raw<Exchange[]>([]);
	recording = $state.raw<SearchResult['recording']>(undefined);
	unwritten = $state<string[]>([]);
	unfolded = $state<string[]>([]);
	selected = $state('');
	/** Its panel hides the list. */
	wide = $state(false);
	/** Counts the changes of the project, for what is shown beside the list. */
	version = $state(0);

	/** Those seen since the project is open: the API has no list of them. */
	hosts = $state<string[]>([]);
	agents = $state<string[]>([]);

	#before: string | undefined; // where to read on
	#search: AbortController | undefined;
	#stale = false;
	#reading = false;

	rows: Row[] = $derived.by(() => {
		const rows: Row[] = [];
		const all = this.exchanges;
		for (let i = 0; i < all.length; ) {
			const e = all[i];
			let end = i + 1;
			while (e.sequence && all[end]?.sequence === e.sequence) end++;
			const group = all.slice(i, end);
			const open = group.length > 1 && this.unfolded.includes(e.sequence!);
			if (group.length > 1) rows.push({ kind: 'sequence', key: e.sequence!, exchanges: group, open });
			if (group.length === 1 || open) for (const exchange of group) rows.push({ kind: 'exchange', key: exchange.id, exchange, inside: open });
			i = end;
		}
		return rows;
	});

	/**
	 * Follows the project while the page is seen. A browser opens six connections to Voight
	 * at most, for all its tabs together: hidden ones that kept theirs would block the others.
	 */
	async follow(signal: AbortSignal) {
		for (let pause = 500; !signal.aborted; pause = Math.min(pause * 2, 5000)) {
			await seen(signal);
			const hidden = new AbortController();
			const look = () => document.hidden && hidden.abort();
			document.addEventListener('visibilitychange', look);
			try {
				await watch((project) => {
					pause = 500;
					this.trouble = '';
					if (project !== this.project) this.#reset(project);
					this.version++;
					this.refresh();
				}, AbortSignal.any([signal, hidden.signal]));
			} catch (e) {
				if (isRefused(e)) {
					this.trouble = 'refused';
					return;
				}
			} finally {
				document.removeEventListener('visibilitychange', look);
			}
			if (signal.aborted) return;
			if (hidden.signal.aborted) continue;
			this.trouble = 'silent';
			await new Promise((over) => setTimeout(over, pause));
		}
	}

	#reset(project: string) {
		this.#search?.abort(); // its exchanges are of the other project
		forget();
		sitemap.reset();
		this.project = project;
		this.filter = { ...none };
		this.exchanges = [];
		this.loaded = false;
		this.selected = '';
		this.wide = false;
		this.hosts = this.agents = this.unfolded = [];
		this.#before = undefined;
	}

	/** Changes the filter and starts again from the last exchange. */
	set(change: Partial<Filter>) {
		this.filter = { ...this.filter, ...change };
		this.exchanges = [];
		this.loaded = false;
		this.#before = undefined;
		this.#search?.abort();
		this.refresh();
	}

	/** Reads again what is shown: an exchange changes until its end, and its callbacks come later. */
	async refresh() {
		this.#stale = true;
		if (this.#reading) return;
		this.#reading = true;
		while (this.#stale) {
			this.#stale = false;
			const limit = Math.min(Math.max(this.exchanges.length, page), most);
			await this.#read({ ...request(this.filter), limit }, (r) => {
				const last = r.exchanges.at(-1);
				// Those older than what was read again stay as they were.
				const rest = r.before && last ? this.exchanges.slice(this.exchanges.findIndex((e) => e.id === last.id) + 1 || this.exchanges.length) : [];
				this.exchanges = [...r.exchanges, ...rest];
				if (rest.length === 0) this.#before = r.before;
				this.recording = r.recording;
				this.unwritten = r.unwritten ?? [];
			});
			await this.#settings();
		}
		this.#reading = false;
	}

	/** Reads older exchanges. */
	async more() {
		if (!this.#before || this.#reading) return;
		this.#reading = true;
		await this.#read({ ...request(this.filter), before: this.#before, limit: page }, (r) => {
			this.exchanges = [...this.exchanges, ...r.exchanges];
			this.#before = r.before;
		});
		this.#reading = false;
		if (this.#stale) this.refresh();
	}

	async #read(r: SearchRequest, take: (r: SearchResult) => void) {
		const search = (this.#search = new AbortController());
		try {
			const result = await call<SearchResult>('search', r, search.signal);
			if (search.signal.aborted) return;
			take(result);
			this.error = '';
			this.loaded = true;
			const add = (known: string[], found: string[]) => {
				const fresh = [...new Set(found)].filter((name) => !known.includes(name));
				return fresh.length > 0 ? [...known, ...fresh].sort() : known;
			};
			this.hosts = add(this.hosts, result.exchanges.map((e) => e.host));
			this.agents = add(this.agents, result.exchanges.map((e) => e.actor).filter((name) => name.startsWith('agent:')));
		} catch (e) {
			if (!search.signal.aborted && e instanceof CallError) {
				this.error = e.message;
				this.loaded = true;
			}
		}
	}

	async #settings() {
		try {
			const c = await call<Configuration>('configure');
			this.identities = c.identities ?? [];
			this.scope = c.allowed?.length ? c.allowed.join(', ') : 'every host in scope';
		} catch {
			// the stream of events tells when the daemon is gone
		}
	}

	fold(sequence: string) {
		this.unfolded = this.unfolded.includes(sequence) ? this.unfolded.filter((s) => s !== sequence) : [...this.unfolded, sequence];
	}

	/** Shows an exchange beside the list, whatever the filter. */
	select(id: string) {
		this.selected = id;
		const sequence = this.exchanges.find((e) => e.id === id)?.sequence;
		if (sequence && !this.unfolded.includes(sequence)) this.unfolded = [...this.unfolded, sequence];
	}

	/** Selects the exchange above or below, among those listed. */
	step(by: 1 | -1) {
		const all = this.rows.filter((r) => r.kind === 'exchange');
		const at = all.findIndex((r) => r.key === this.selected);
		const next = at < 0 ? all[0] : all[at + by];
		if (next) this.select(next.key);
	}
}

export const history = new History();
