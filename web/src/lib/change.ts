// What a replay changed in the request that it replays. The API compares answers only.

import { raw } from './api.js';
import { decode, isJSON } from './content.js';

export interface Change {
	/** Where it is: "path", "query id", "body url", "Cookie". */
	where: string;
	before?: string;
	after?: string;
}

interface Request {
	version: string;
	method: string;
	path: string;
	headers: Map<string, string>;
	body: string;
}

/** Reads a request of HTTP/1.1, or the listing of one of HTTP/2. */
export function parse(text: string): Request {
	const end = /\r?\n\r?\n/.exec(text);
	const [first, ...lines] = text.slice(0, end?.index ?? text.length).split(/\r?\n/);
	const [method = '', path = '', version = ''] = first.split(' ');
	const r: Request = { version, method, path, headers: new Map(), body: end ? text.slice(end.index + end[0].length) : '' };
	if (first === 'HTTP/2') r.version = first;
	for (const line of lines) {
		const colon = line.indexOf(':', 1);
		if (colon < 0) continue;
		const name = line.slice(0, colon).toLowerCase();
		const value = line.slice(colon + 1).trim();
		if (name === ':method') r.method = value;
		else if (name === ':path') r.path = value;
		else if (name !== ':scheme') {
			const known = name === ':authority' ? 'host' : name;
			const before = r.headers.get(known);
			r.headers.set(known, before === undefined ? value : before + ', ' + value);
		}
	}
	return r;
}

function leaves(value: unknown, at = '', out = new Map<string, string>()) {
	if (value && typeof value === 'object') {
		for (const [key, inner] of Object.entries(value)) leaves(inner, Array.isArray(value) ? `${at}[${key}]` : at ? `${at}.${key}` : key, out);
	} else out.set(at, typeof value === 'string' ? value : JSON.stringify(value));
	return out;
}

const parameters = (text: string) => new Map(new URLSearchParams(text));

function between(what: string, a: Map<string, string>, b: Map<string, string>): Change[] {
	return [...new Set([...a.keys(), ...b.keys()])]
		.filter((name) => a.get(name) !== b.get(name))
		.map((name) => ({ where: what ? `${what} ${name}` : name, before: a.get(name), after: b.get(name) }));
}

// They follow the rest, or belong to one version.
const derived = new Set(['content-length', 'transfer-encoding', 'connection']);
const plain = (headers: Map<string, string>) => new Map([...headers].filter(([name]) => !derived.has(name)));

export function changes(before: string, after: string): Change[] {
	const [a, b] = [parse(before), parse(after)];
	const out: Change[] = [];
	const one = (where: string, x: string, y: string) => x !== y && out.push({ where, before: x, after: y });
	one('version', a.version, b.version);
	one('method', a.method, b.method);
	const [pathA, queryA = ''] = a.path.split(/\?(.*)/s);
	const [pathB, queryB = ''] = b.path.split(/\?(.*)/s);
	one('path', pathA, pathB);
	out.push(...between('query', parameters(queryA), parameters(queryB)));
	out.push(...between('', plain(a.headers), plain(b.headers)));
	if (a.body !== b.body) {
		const form = (r: Request) => r.headers.get('content-type')?.includes('x-www-form-urlencoded');
		const inside = isJSON(a.body) && isJSON(b.body) ? between('body', leaves(JSON.parse(a.body)), leaves(JSON.parse(b.body)))
			: form(a) && form(b) ? between('body', parameters(a.body), parameters(b.body)) : [];
		out.push(...(inside.length > 0 ? inside : [{ where: 'body', before: a.body, after: b.body }]));
	}
	return out;
}

const secret = new Set(['cookie', 'authorization']);

/** The changes in a few words, for a line of the history. */
export function summary(all: Change[]): string {
	return all.map(({ where, after }) => {
		const name = where.replace(/^(query|body) /, '');
		if (after === undefined) return `${name} removed`;
		if (secret.has(where) || where === 'body') return `${name} changed`;
		if (where === 'version') return `over ${after}`;
		return `${name} \u2192 ${where === 'path' ? after.split('/').pop() || after : after}`;
	}).join(', ');
}

const known = new Map<string, Promise<Change[]>>();

/** The changes of a replay, kept: a request does not change once it is recorded. */
export function changesOf(id: string, base: string): Promise<Change[]> {
	let found = known.get(id);
	if (!found) {
		found = Promise.all([raw(base, 'request'), raw(id, 'request')]).then(([a, b]) => changes(decode(a.data), decode(b.data)));
		found.catch(() => known.delete(id));
		known.set(id, found);
	}
	return found;
}

/** Forgets all: another project has the same identifiers. */
export const forget = () => known.clear();
