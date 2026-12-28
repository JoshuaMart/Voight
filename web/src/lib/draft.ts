// What the repeater does with a request, without the daemon: the edits that change a
// value, and what differs from the original. The bytes themselves are changed by the
// daemon only.

import { fromLineEnds, textOf } from './content.js';
import type { Draft, Edit, Field, Identity } from './types.js';

/** A field with its rank among those of the same name, which an edit needs. */
export interface Place extends Field {
	key: string;
	name: string;
	index: number;
	/** What it holds, or nothing if it is not text. */
	text?: string;
}

const pseudo = new Set([':method', ':path', ':scheme']);

/** The fields of a request, without those of its first line. */
export function places(draft: Draft | undefined): Place[] {
	const count = new Map<string, number>();
	const out: Place[] = [];
	for (const field of draft?.fields ?? []) {
		// Host has another name in HTTP/2, and an edit accepts this one in both.
		const name = field.part === 'header' && field.name === ':authority' ? 'Host' : (field.name ?? '');
		if (field.part === 'path' || (field.part === 'header' && pseudo.has(name))) continue;
		const same = field.part + ' ' + (field.part === 'header' ? name.toLowerCase() : name);
		const index = count.get(same) ?? 0;
		count.set(same, index + 1);
		out.push({ ...field, name, index, key: `${same} ${index}`, text: field.value.base64 === undefined ? textOf(field.value) : undefined });
	}
	return out;
}

/** The names of the places whose value is not the one of the original. */
export function changed(now: Place[], original: Place[]): Set<string> {
	const before = new Map(original.map((p) => [p.key, p.value.text ?? p.value.base64]));
	return new Set(now.filter((p) => before.get(p.key) !== (p.value.text ?? p.value.base64)).map((p) => p.key));
}

/** Encodes what a URL cannot hold, and leaves the rest as it is typed. */
export function loose(text: string, also = ''): string {
	let out = '';
	for (const c of text) {
		if (c > ' ' && c < '\x7f' && !also.includes(c)) out += c;
		else for (const byte of new TextEncoder().encode(c)) out += '%' + byte.toString(16).toUpperCase().padStart(2, '0');
	}
	return out;
}

function isValue(text: string) {
	try {
		JSON.parse(text);
		return true;
	} catch {
		return false;
	}
}

// The names that the daemon knows, as "placeholder" in internal/edit/names.go. Any other
// text between braces is a test of template injection.
const name = /\{\{(?:oob(?:\.(?:https?|smtp))?(?:\.\d{1,4}[mhd])?|[\w-]+\.(?:(?:cookie|set-cookie|authorization|proxy-authorization)(?:\.[^{}\r\n]+)?|(?:header|token|field)\.[^{}\r\n]+))\}\}/;

/** The value of an edit, for what is typed in the place of a field, which shows it with [lineEnds]. */
export function valueFor(part: string, typed: string, multipart = false): Pick<Edit, 'value' | 'raw'> {
	const text = fromLineEnds(typed, true);
	// The daemon encodes the value of a name such as {{bob.token.csrf}} for its place, and
	// only in a value that it encodes.
	const named = name.test(text);
	if (part === 'query' || (part === 'form' && !multipart)) return named ? { value: text } : { value: loose(text, '&#'), raw: true };
	if (part === 'json') {
		if (!isValue(text)) return { value: text };
		return named ? { value: JSON.parse(text) } : { value: text.trim(), raw: true }; // JSON.parse would round a large number
	}
	return part === 'header' && /[\r\n]/.test(text) ? { value: text, raw: true } : { value: text };
}

/** The edits that give a request another path, with its query. */
export function pathEdits(before: string, after: string): Edit[] {
	const cut = (path: string) => {
		const at = path.indexOf('?');
		return at < 0 ? [path] : [path.slice(0, at), path.slice(at + 1)];
	};
	const [path, query] = cut(before);
	const [newPath, newQuery] = cut(after);
	const out: Edit[] = [];
	// What is typed may be the path already, once encoded.
	const [written, asked] = [loose(newPath, '#'), newQuery === undefined ? undefined : loose(newQuery, '#')];
	if (written !== path) out.push({ op: 'set', part: 'path', value: written, raw: true });
	if (asked === undefined && query !== undefined) out.push({ op: 'remove', part: 'query' });
	else if (asked !== query) out.push({ op: 'set', part: 'query', value: asked, raw: true });
	return out;
}

/** The length that a request announces, or none, when it is not the one of what follows its head. */
export function wrongLength(text: string): { said?: string; real: number } | undefined {
	const end = /\r?\n\r?\n/.exec(text);
	const head = end ? text.slice(0, end.index) : text;
	const said = [...head.matchAll(/^content-length:[ \t]*(.*?)[ \t]*$/gim)].map((m) => m[1]);
	if (said.length > 1 || /^transfer-encoding:/im.test(head)) return undefined;
	const real = end ? new TextEncoder().encode(text.slice(end.index + end[0].length)).length : 0;
	return said[0] === String(real) || (said.length === 0 && real === 0) ? undefined : { said: said[0], real };
}

/** The host of a target, as "Host" in internal/scope writes it. */
export function hostOf(target: string) {
	const host = target.replace(/^\w+:\/\//, '').replace(/\/.*$/, '').replace(/:\d*$/, '').replace(/^\[|\]$/g, '').replace(/\.$/, '').toLowerCase();
	try {
		return /[^\0-\x7f]/.test(host) ? new URL('http://' + host).hostname : host;
	} catch {
		return host; // it is being typed
	}
}

/** The accounts whose secrets may go to a host. */
export const accountsOf = (all: Identity[], host: string) =>
	all.filter((i) => i.hosts?.some((h) => h === '*' || h === host || (h.startsWith('*.') && host.endsWith(h.slice(1))))).map((i) => i.name);
