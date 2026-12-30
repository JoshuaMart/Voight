// The settings in words, and what the page reads of what is typed.

import type { Certificate, Change, Condition, Identity, Rule } from './types.js';

export const conditions: Condition[] = ['host', 'method', 'path', 'status', 'type'];

/** Reads a list of hosts, with commas, spaces or lines between them. */
export const listOf = (text: string) => text.split(/[\s,]+/).filter(Boolean);

/** Reads one value a line. */
export const linesOf = (text: string) => text.split('\n').map((line) => line.trim()).filter(Boolean);

/** Reads a number of requests per second, none for no limit, or nothing if it is not one. */
export function rateOf(text: string): number | undefined {
	const written = text.trim().replace(',', '.');
	return /^\d*\.?\d*$/.test(written) && written !== '.' ? Number(written) : undefined;
}

const quoted = (text = '') => `“${text}”`;

/** What a rule does. */
export function ruleWords(r: Rule): string {
	const part = { line: 'the start line', body: 'the body' }[r.part] ?? 'the header ' + r.name;
	const find = (r.regexp ? 'what matches ' : '') + quoted(r.find);
	let what: string;
	if (r.action === 'add') what = r.part === 'header' ? `${part} with ${quoted(r.with)}` : `${quoted(r.with)} to ${part}`;
	else if (r.action === 'remove') what = !r.find ? part : r.part === 'header' ? `${part} when it has ${find}` : `${find} from ${part}`;
	else what = r.find ? `${find} with ${quoted(r.with)} in ${part}` : `the value of ${part} with ${quoted(r.with)}`;
	const when = conditions.filter((c) => r.if?.[c]).map((c) => `${c === 'type' ? 'content type' : c} ${r.if![c]}`);
	return `On a ${r.on}, ${r.action} ${what}${when.length ? ', if ' + when.join(' and ') : ''}`;
}

/** Keeps of a rule what its action has a use for: the API refuses the rest. */
export function ruleOf(r: Rule): Rule {
	const out: Rule = { on: r.on, part: r.part, action: r.action };
	if (r.part === 'header') out.name = r.name?.trim();
	if (r.action !== 'add' && r.find) [out.find, out.regexp] = [r.find, r.regexp || undefined];
	if (r.action !== 'remove') out.with = r.with;
	const when = conditions.filter((c) => r.if?.[c]?.trim() && (c !== 'status' || r.on === 'response'));
	if (when.length) out.if = Object.fromEntries(when.map((c) => [c, r.if![c]!.trim()]));
	return out;
}

/** What an account has, by the names that the API removes them with. */
export const partsOf = (i: Identity) => [
	...(i.cookies ?? []).map((name) => ({ key: 'cookie.' + name, text: 'cookie ' + name })),
	...(i.headers ?? []).map((name) => ({ key: 'header.' + name, text: 'header ' + name })),
	...(i.tokens ?? []).map((name) => ({ key: 'token.' + name, text: 'token ' + name }))
];

export const accountWords = (i: Identity) => partsOf(i).map((p) => p.text).join(', ') + (i.from?.length ? ', from ' + i.from.join(', ') : '');

/** What a change did. A removed rule or account has no value. */
export function changeWords(c: Change): string {
	const hosts = (list: unknown, none: string) => (Array.isArray(list) && list.length ? list.join(', ') : none);
	if (c.name === 'scope') {
		const { allowed, excluded } = (c.value ?? {}) as { allowed?: string[]; excluded?: string[] };
		return `Scope: ${hosts(allowed, 'every host')}${excluded?.length ? ', except ' + excluded.join(', ') : ''}`;
	}
	if (c.name === 'rate') return c.value ? `Rate: ${c.value} per second` : 'Rate: no limit';
	if (c.name === 'stop after') return c.value ? `Stop a host after ${c.value} failure${c.value === 1 ? '' : 's'} in a row` : 'Never stop a host that fails';
	if (c.name === 'headers') return 'Headers added to a URL: ' + hosts(c.value, 'none');
	if (c.name === 'never decrypt') return 'Never decrypted: ' + hosts(c.value, 'none');
	const [kind, name] = c.name.split(/ (.*)/s);
	if (kind === 'rule') return c.value ? `Rule ${name}: ${ruleWords(c.value as Rule)}` : `Rule ${name} removed`;
	if (kind === 'identity') return c.value ? `Account ${name}: ${accountWords(c.value as Identity)}` : `Account ${name} removed`;
	if (kind === 'route') return c.value ? `Route corrected: ${(c.value as { template?: { path: string } }).template?.path ?? name}` : `Correction ${name} of a route removed`;
	return `${c.name}: ${JSON.stringify(c.value)}`;
}

export interface Part {
	/** What the API takes, such as cookie.session. */
	take: string;
	text: string;
	likely: boolean;
}

/** The names of the cookies that hold a session, as "secretName" in internal/mask/common.go. */
const session = /sess|^s?sid$|[._-]sid$|auth|token|jwt|key|secret|csrf|xsrf|forgery|pass|pwd|otp|remember|credential/i;
/** Those of the headers. Fewer: many have a "key" that is none, such as Sec-WebSocket-Key. */
const secret = /auth|token|sess|jwt|sid$|csrf|xsrf|api[-_]?key|secret/i;

/** What an exchange has that may tell who sent it, those likely first. */
export function takable(fields: { part: string; name?: string }[], responseHead: string): Part[] {
	const parts = new Map<string, Part>();
	const add = (take: string, text: string, likely: boolean) => parts.has(take) || parts.set(take, { take, text, likely });
	for (const { part, name = '' } of fields) {
		if (part === 'cookie' && name) add('cookie.' + name, 'cookie ' + name, session.test(name));
		else if (part === 'header' && /^(proxy-)?authorization$/i.test(name)) add(name.toLowerCase(), 'header ' + name, true);
		else if (part === 'header' && !/^cookie$/i.test(name) && secret.test(name)) add('header.' + name, 'header ' + name, true);
	}
	for (const [, name, value] of responseHead.matchAll(/^([\w-]+):[ \t]*(.*)$/gm)) {
		if (/^set-cookie$/i.test(name)) {
			const cookie = value.split('=')[0].trim();
			// An empty one signs out.
			if (!cookie || /^[^=]*=\s*(;|$)/.test(value)) continue;
			// The one of the request is then an old one.
			const old = parts.get('cookie.' + cookie);
			if (old) old.likely = false;
			add('set-cookie.' + cookie, `cookie ${cookie} that the answer sets`, session.test(cookie));
		} else if (secret.test(name) && !/^(www|proxy)-authenticate$/i.test(name)) add('response-header.' + name, `header ${name} of the answer`, false);
	}
	return [...parts.values()].sort((a, b) => Number(b.likely) - Number(a.likely));
}

/** One run of Chrome through the proxy, with nothing to install. */
export function chrome(c: Certificate, mac: boolean): string {
	const program = mac ? '"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"' : 'chrome';
	return `${program} --user-data-dir=/tmp/voight-chrome --proxy-server=http://${c.proxy} --proxy-bypass-list='<-loopback>' --ignore-certificate-errors-spki-list=${c.key_hash}`;
}
