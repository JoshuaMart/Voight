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
	text?: string;
	before?: string;
	limit?: number;
}

export interface SearchResult {
	exchanges: Exchange[];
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

export interface Configuration {
	project: string;
	allowed: string[] | null;
	excluded: string[] | null;
}
