import { call } from './api.js';
import { Pages, type Part } from './pages.svelte.js';
import { project } from './project.svelte.js';
import type { Exchange, SearchRequest, SearchResult } from './types.js';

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

class History extends Pages<Exchange, SearchResult> {
	filter = $state<Filter>({ ...none });
	recording = $state.raw<SearchResult['recording']>(undefined);
	unwritten = $state<string[]>([]);
	unfolded = $state<string[]>([]);
	selected = $state('');

	/** Those seen since the project is open: the API has no list of them. */
	hosts = $state<string[]>([]);
	agents = $state<string[]>([]);

	rows: Row[] = $derived.by(() => {
		const rows: Row[] = [];
		const { all } = this;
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

	constructor() {
		super(200, 1000);
		project.onOpen(() => this.#reset());
		project.onChange(() => this.refresh());
	}

	#reset() {
		this.clear();
		this.filter = { ...none };
		this.selected = '';
		this.hosts = this.agents = this.unfolded = [];
	}

	/** Changes the filter and starts again from the last exchange. */
	set(change: Partial<Filter>) {
		this.filter = { ...this.filter, ...change };
		this.clear();
		this.refresh();
	}

	protected ask(part: Part, signal: AbortSignal) {
		return call<SearchResult>('search', { ...request(this.filter), ...part }, signal);
	}

	protected found(r: SearchResult, part: Part) {
		if (!part.before) [this.recording, this.unwritten] = [r.recording, r.unwritten ?? []];
		const add = (known: string[], found: string[]) => {
			const fresh = [...new Set(found)].filter((name) => !known.includes(name));
			return fresh.length > 0 ? [...known, ...fresh].sort() : known;
		};
		this.hosts = add(this.hosts, r.exchanges.map((e) => e.host));
		this.agents = add(this.agents, r.exchanges.map((e) => e.actor).filter((name) => name.startsWith('agent:')));
		return r.exchanges;
	}

	fold(sequence: string) {
		this.unfolded = this.unfolded.includes(sequence) ? this.unfolded.filter((s) => s !== sequence) : [...this.unfolded, sequence];
	}

	/** Shows an exchange beside the list, whatever the filter. */
	select(id: string) {
		this.selected = id;
		const sequence = this.all.find((e) => e.id === id)?.sequence;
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
