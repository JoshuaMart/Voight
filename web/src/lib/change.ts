// What a replay changed in the request that it replays. The API compares answers only.

import { raw } from './api.js';
import { decode, isJSON, jsonTokens } from './content.js';
import { project } from './project.svelte.js';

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

/** A value as it is written, which is what is compared, and as it is read. */
interface Value {
	raw: string;
	shown: string;
}

/** Values by their names. One given again has its rank: a target may read any of them. */
class Values extends Map<string, Value> {
	put(name: string, raw: string, shown: string) {
		let key = name;
		for (let rank = 2; this.has(key); rank++) key = `${name} (${rank})`;
		this.set(key, { raw, shown });
	}
}

/** The values of a JSON document. Parsing it would round the large numbers and drop the names given twice. */
function leaves(text: string): Values {
	const tokens = jsonTokens(text);
	const out = new Values();
	// The arrays and the objects around a value. A document may be deeper than calls can be.
	const around: { at: string; object: boolean; index: number }[] = [];
	for (let next = 0, at = ''; ; ) {
		const token = tokens[next++];
		const end = token === '{' ? '}' : token === '[' ? ']' : '';
		if (end && tokens[next] !== end) around.push({ at, object: token === '{', index: 0 });
		else {
			if (end) next++;
			out.put(at, token + end, token[0] === '"' ? JSON.parse(token) : token + end);
			while (around.length > 0 && tokens[next] !== ',') {
				around.pop();
				next++;
			}
			if (around.length === 0) return out;
			next++;
			around.at(-1)!.index++;
		}
		const inside = around.at(-1)!;
		if (inside.object) {
			const name = JSON.parse(tokens[next]);
			next += 2; // with its colon
			at = inside.at ? `${inside.at}.${name}` : name;
		} else at = `${inside.at}[${inside.index}]`;
	}
}

/** The parameters of a query or of a form. */
function parameters(text: string): Values {
	const out = new Values();
	for (const pair of text.split('&')) {
		if (!pair) continue;
		const [[name, value]] = new URLSearchParams('&' + pair); // which drops a "?" that comes first
		out.put(name, pair, value);
	}
	return out;
}

const verbatim = (headers: Map<string, string>) => new Map([...headers].map(([name, value]): [string, Value] => [name, { raw: value, shown: value }]));

function between(what: string, a: Map<string, Value>, b: Map<string, Value>): Change[] {
	return [...new Set([...a.keys(), ...b.keys()])].flatMap((name) => {
		const [before, after] = [a.get(name), b.get(name)];
		if (before?.raw === after?.raw) return [];
		// Two ways to write one value: only the bytes tell them apart.
		const as = before?.shown === after?.shown ? 'raw' : 'shown';
		return [{ where: [what, name].filter(Boolean).join(' '), before: before?.[as], after: after?.[as] }];
	});
}

// They belong to one version of HTTP.
const ofVersion = ['content-length', 'transfer-encoding', 'connection'];

/** The headers to compare. A length that follows a body that changed is no change of anybody. */
function compared(r: Request, other: Request): Map<string, Value> {
	const out = verbatim(r.headers);
	if (r.version !== other.version) for (const name of ofVersion) out.delete(name);
	else if (r.body !== other.body && follows(r) && follows(other)) out.delete('content-length');
	return out;
}

const follows = ({ headers, body }: Request) => {
	const said = headers.get('content-length');
	// The length of bytes that are not text is not known here.
	return said === undefined || body.includes('\\x') || said === String(new TextEncoder().encode(body).length);
};

export function changes(before: string, after: string): Change[] {
	const [a, b] = [parse(before), parse(after)];
	const out: Change[] = [];
	const one = (where: string, x: string, y: string) => x !== y && out.push({ where, before: x, after: y });
	one('version', a.version, b.version);
	one('method', a.method, b.method);
	const [pathA, queryA = ''] = a.path.split(/\?(.*)/s);
	const [pathB, queryB = ''] = b.path.split(/\?(.*)/s);
	const known = out.length;
	one('path', pathA, pathB);
	out.push(...between('query', parameters(queryA), parameters(queryB)));
	// The order, or a separator.
	if (out.length === known) one('path', a.path, b.path);
	out.push(...between('', compared(a, b), compared(b, a)));
	if (a.body !== b.body) {
		const form = (r: Request) => r.headers.get('content-type')?.includes('x-www-form-urlencoded');
		const inside = isJSON(a.body) && isJSON(b.body) ? between('body', leaves(a.body), leaves(b.body))
			: form(a) && form(b) ? between('body', parameters(a.body), parameters(b.body)) : [];
		return out.concat(inside.length > 0 ? inside : [{ where: 'body', before: a.body, after: b.body }]);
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

project.onOpen(() => known.clear()); // which has the same identifiers
