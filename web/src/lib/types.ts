// What the API answers, as far as the interface reads it. The Go types of
// internal/service say the rest.

export interface Exchange {
	id: string;
	sequence?: string;
	base?: string;
	actor: string;
	at: string;
	scheme: string;
	host: string;
	port: number;
	method: string;
	path: string;
	status?: number;
	type?: string;
	outcome?: string;
	open?: boolean;
	assumed?: boolean;
	protocol?: string;
	reset?: string;
	not_sent?: string;
	request_size: number;
	response_size: number;
	wait_ms?: number;
	/** To the end of the response, when it is far from `wait_ms`. */
	whole_ms?: number;
	/** How long the answer was waited for, and how long the connection took to open, when it ended by timeout. */
	gave_up_ms?: number;
	opened_ms?: number;
	tags?: string[];
	rules?: string[];
	callbacks?: Record<string, number>;
}

export interface SearchRequest {
	host?: string;
	status?: string[];
	actor?: string;
	not_sent?: boolean;
	callback?: boolean;
	/** An exchange: those of its route. */
	route?: string;
	/** Those made as this identity, "anonymous" or "undeclared". */
	as?: string;
	text?: string;
	before?: string;
	limit?: number;
}

export interface SearchResult {
	exchanges: Exchange[];
	/** How many match in all. Absent when only reading more would tell it. */
	total?: number;
	before?: string;
	unwritten?: string[];
	recording?: { failing?: string; missed?: number };
}

export interface Bytes {
	text?: string;
	base64?: string;
}

export interface Excerpt {
	content?: Bytes;
	binary?: string;
	from: number;
	size: number;
	encoding?: string;
	problem?: string;
}

export interface Notice {
	kind: string;
	count: number;
	detail: string;
}

export interface Message {
	head?: Excerpt;
	body?: Excerpt;
	size: number;
	complete: boolean;
	notices?: Notice[];
}

export interface WebSocketMessage {
	number: number;
	at: string;
	outgoing: boolean;
	kind: string;
	size: number;
	content: Excerpt;
}

export interface Reading {
	exchange: Exchange;
	sequence?: Sequence;
	notes?: { actor: string; at: string; text: string }[];
	secrets?: string[];
	hooks?: Hook[];
	request?: Message;
	response?: Message;
	connection?: { remote: string; tls?: { version?: string; cipher?: string } };
	messages?: { count: number; shown: WebSocketMessage[] };
}

export interface Hook {
	id: string;
	address: string;
	place?: string;
	state: string;
}

export interface Interaction {
	id: string;
	hook: string;
	exchange?: string;
	place?: string;
	type: string;
	at: string;
	source: string;
	content?: Excerpt;
}

export interface OOB {
	hooks: Hook[];
	interactions: Interaction[];
	off?: string;
	failing?: string;
}

export interface Difference {
	where: string;
	before?: string;
	after?: string;
}

export interface Comparison {
	before: Exchange;
	after: Exchange;
	headers: Difference[];
	how: string;
	same_body?: boolean;
	body: Difference[];
	count: number;
}

export interface Project {
	name: string;
	open: boolean;
}

export interface Edit {
	op: 'set' | 'add' | 'remove' | 'convert';
	part?: string;
	name?: string;
	index?: number;
	value?: unknown;
	raw?: boolean;
	to?: string;
}

export interface Loss {
	field?: string;
	what: string;
}

export interface Field {
	part: string;
	name?: string;
	value: Bytes;
}

/** A request that did not leave. */
export interface Draft {
	request: Bytes;
	protocol: string;
	method: string;
	path: string;
	fields: Field[] | null;
	lost?: Loss[];
}

/** What a send did to be the one of an account. */
export interface Applied {
	name: string;
	removed: string[] | null;
	added: string[] | null;
	suspects?: string[];
	csrf?: string[];
	unread?: string;
	same?: boolean;
	doubt?: string;
	renewed?: string[];
}

export interface Replay {
	id?: string;
	exchanges?: Exchange[] | null;
	connections?: { outcome?: string; error?: string }[] | null;
	as?: Applied;
	lost?: Loss[];
	comparison?: Comparison;
	accounts?: { name: string; replay?: Replay; error?: { message: string; exchanges?: string[] } }[];
}

export interface Identity {
	name: string;
	hosts: string[] | null;
	/** Only their names: no answer has the values. */
	cookies?: string[];
	headers?: string[];
	tokens?: string[];
	from?: string[];
	warnings?: string[];
}

/** One change that the proxy makes in what goes through it. */
export interface Rule {
	id?: string;
	on: string;
	part: string;
	action: string;
	name?: string;
	find?: string;
	regexp?: boolean;
	with?: string;
	if?: Partial<Record<Condition, string>>;
}

export type Condition = 'host' | 'method' | 'path' | 'status' | 'type';

/** One value that a setting took. */
export interface Change {
	id: number;
	name: string;
	value: unknown;
	actor: string;
	at: string;
}

export interface Configuration {
	identities?: Identity[];
	project: string;
	allowed: string[] | null;
	excluded: string[] | null;
	rate: number;
	/** Failures in a row that stop a host, absent for never. */
	stop_after?: number;
	stopped?: string[];
	/** What a request made from a URL gets, "default" standing for those of Chrome. */
	headers?: string[] | null;
	never_decrypt: string[] | null;
	rules: Rule[] | null;
	kept_connections?: number;
	changes?: Change[];
	changes_left?: number;
}

export interface ProxyStatus {
	/** Absent when it does not run. */
	address?: string;
	connections: number;
	ignored: { host: string; connections: number; excluded?: boolean }[];
	problems: { kind: string; host: string; count: number; last: string; detail?: string }[];
	not_shown?: number;
	recording?: { failing?: string; missed?: number };
}

export interface Certificate {
	name: string;
	sha256: string;
	key_hash: string;
	pem: string;
	proxy?: string;
}

/** What an agent asked of Voight. */
export interface Call {
	id: string;
	actor: string;
	at: string;
	/** Absent while it runs. */
	ended_at?: string;
	name: string;
	/** "read", "send", "note" or "configure". */
	kind?: string;
	/** The identifier that it names first, and the rest in one line. */
	about?: string;
	asked?: string;
	found?: string;
	error?: string;
	/** The first ones that it made. */
	exchanges?: Exchange[];
	made?: number;
	/** How many have each status, when there are several. */
	statuses?: Record<string, number>;
}

export interface Agent {
	name: string;
	/** It reads the cookies and the tokens, which the owner chose. */
	in_clear?: boolean;
	calls: number;
	last: string;
	running?: Call[];
}

export interface Activity {
	agents: Agent[];
	calls: Call[];
	callbacks?: Interaction[];
	callbacks_left?: number;
	before?: string;
}

/** Which requests of the browser are held, and how long. */
export interface HoldRequest {
	host?: string;
	method?: string;
	path?: string;
	seconds?: number;
}

export interface HeldRequest {
	id: string;
	since: string;
	until: string;
	now: string;
	scheme: string;
	host: string;
	port: number;
	protocol: string;
	method: string;
	path: string;
	request: Bytes;
}

export interface Left {
	id: string;
	expired?: boolean;
	exchange?: string;
	not_sent?: string;
}

export interface HoldEvent {
	held?: HeldRequest;
	left?: Left;
}

/** A sequence without its steps and its exchanges. */
export interface Played {
	id: string;
	actor: string;
	at: string;
	scheme: string;
	host: string;
	port: number;
	outcome: string;
	duration_ms: number;
	connections: number;
	exchanges: number;
	/** 0 stands for no response. */
	statuses?: Record<string, number>;
}

export interface Sequence extends Omit<Played, 'connections' | 'exchanges' | 'statuses'> {
	error?: string;
	connections: Connection[];
	exchanges: (Exchange & { span?: Span })[];
	hooks?: Hook[];
}

/** Milliseconds from the start of the sequence. Those unknown are absent. */
export interface Span {
	sending_ms?: number;
	sent_ms?: number;
	answering_ms?: number;
	answered_ms?: number;
}

export interface Connection {
	id: string;
	protocol?: string;
	remote?: string;
	outcome?: string;
	error?: string;
	open_ms?: number;
	ready_ms?: number;
	steps: Step[];
	exchanges?: string[];
	unparsed?: number;
	leftover?: Excerpt;
	leftover_exchange?: string;
}

export interface Step {
	kind: string;
	name?: string;
	responses?: number;
	split?: number[];
	ms?: number;
	hold?: boolean;
	ignore_window?: boolean;
	frames?: string[];
	outcome?: string;
	error?: string;
	start_ms?: number;
	end_ms?: number;
	got?: number;
	size?: number;
	written?: number;
	writes?: number;
	stream?: number;
	unsent?: number;
	released?: number;
	early?: number;
	packets?: number;
	bytes?: number;
}

export interface Sitemap {
	route?: Route;
	routes: Route[];
	count: number;
	/** Where to read on, absent at the end. */
	next?: number;
	coverage: { routes: number; probed?: number; static?: number; not_replayed: number; not_called: number; parameters: number; not_tried: number };
	not_sent?: number;
}

/** One method on the paths that look alike. */
export interface Route {
	/** Any exchange of it names it. */
	example: string;
	scheme: string;
	host: string;
	port: number;
	method: string;
	path: string;
	corrected?: boolean;
	/** Only tries made it up, and every answer was a 404, a 405, or a page that says so. */
	probed?: boolean;
	/** Only tries made it up, and none got more than a success without a body. */
	empty?: boolean;
	exchanges: number;
	called: { as: string; statuses: Record<string, number> }[];
	not_called?: string[];
	replays: number;
	parameters: Parameter[];
	parameter_count: number;
	not_tried: number;
	// Only for the one asked for.
	formats?: string[];
	types?: string[];
	methods?: { method: string; example: string; probed?: boolean }[];
	replayed?: { actor: string; count: number; changed?: { part: string; name?: string; count: number }[]; same?: number }[];
	written?: { actor: string; count: number }[];
	exchange?: Exchange;
}

export interface Parameter {
	part: string;
	name?: string;
	tried: number;
	as?: Record<string, number>;
	added?: boolean;
}
