import { beforeEach, expect, test, vi } from 'vitest';
import type { Draft, Edit } from './types.js';

interface Asked {
	name: string;
	request: { id?: string; from?: string; protocol?: string; raw?: { text: string }; edits?: Edit[]; as?: string[] };
	answer: (m: unknown) => void;
	refuse: (e: Error) => void;
}

// The daemon, which answers when the test says so.
const daemon = vi.hoisted(() => ({ waiting: [] as Asked[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {
		exchanges: string[] = [];
	},
	call: (name: string, request: never) => new Promise((answer, refuse) => daemon.waiting.push({ name, request, answer, refuse }))
}));

const { CallError } = await import('./api.js');
const { project } = await import('./project.svelte.js');
const { everyone, repeater, Tab } = await import('./repeater.svelte.js');

const turn = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
};

/** The oldest question, once there is one of this name. */
async function asked(name: string) {
	await turn();
	const next = daemon.waiting.shift();
	expect(next?.name).toBe(name);
	return next!;
}

/** Answers with the request as it was given, and a mark for each edit. */
async function drafted() {
	const { request, answer } = await asked('draft');
	const text = (request.raw?.text ?? 'GET /') + (request.edits ?? []).map((e) => '+' + e.value).join('');
	answer({ request: { text }, method: 'GET', path: '/', fields: [] } as unknown as Draft);
	await turn();
}

const edit = (value: string): Edit => ({ op: 'set', part: 'query', name: 'id', value });

beforeEach(() => {
	vi.useFakeTimers();
	daemon.waiting.length = 0;
	project.identities = [];
});

function fromExchange() {
	const tab = new Tab();
	tab.from = 'e1';
	tab.target = 'http://lab.test';
	return tab;
}

test('a change made during a send is still to send', async () => {
	const tab = fromExchange();
	tab.apply(edit('1'));
	await drafted();
	const sent = tab.send();
	const send = await asked('replay');
	tab.apply(edit('2'));
	await drafted();
	send.answer({ exchanges: [{ id: 'e2' }] });
	await sent;
	expect(send.request.edits?.length).toBe(1);
	expect(tab.edits.length).toBe(2);
	expect(tab.dirty).toBe(true);

	const again = tab.send();
	(await asked('replay')).answer({ exchanges: [{ id: 'e3' }] });
	await again;
	expect(tab.dirty).toBe(false);
});

test('what did not leave is still to send', async () => {
	const tab = fromExchange();
	tab.apply(edit('1'));
	await drafted();
	const sent = tab.send();
	(await asked('replay')).refuse(new CallError('not sent: out of scope', 422));
	await sent;
	expect(tab.error).toBe('out of scope');
	expect(tab.dirty).toBe(true);

	const again = tab.send();
	(await asked('replay')).refuse(Object.assign(new CallError('not sent: out of scope', 422), { exchanges: ['e2'] }));
	await again;
	expect([tab.error, tab.shown, tab.dirty]).toEqual(['', 'e2', true]); // the exchange says why
});

test('a first line that says the same asks for nothing', async () => {
	const tab = fromExchange();
	tab.draft = { request: {}, protocol: 'h2', method: 'GET', path: '/a%20b?c=1', fields: [] };
	await tab.setMethod(' GET ');
	await tab.setPath('/a b?c=1');
	expect(daemon.waiting).toEqual([]);
	tab.setPath('/b?c=1');
	const { request, answer } = await asked('draft');
	expect(request.edits).toEqual([{ op: 'set', part: 'path', value: '/b', raw: true }]);
	answer({ request: {} });
	await turn();
	expect(tab.dirty).toBe(true);
});

test('what is typed during a change stays', async () => {
	const tab = fromExchange();
	tab.write('GET /a');
	tab.apply(edit('1'));
	await turn();
	tab.write('GET /ab');
	await drafted(); // of the text before
	await drafted();
	expect(tab.raw?.text).toBe('GET /ab+1');

	tab.setProtocol('h2');
	await turn();
	tab.write('GET /abc');
	await drafted();
	await drafted();
	expect(tab.raw?.text).toBe('GET /abc');
	expect(tab.protocol).toBe('h2');
});

test('the accounts left out of a send are said', async () => {
	const tab = fromExchange();
	tab.as = everyone;
	for (const count of [9, 11]) {
		project.identities = Array.from({ length: count }, (_, i) => ({ name: 'user' + i, hosts: ['lab.test'] })) as never;
		const sent = tab.send();
		const { request, answer } = await asked('replay');
		expect(request.as?.length).toBe(10);
		answer({ accounts: request.as!.map((name, i) => ({ name, replay: { exchanges: [{ id: 'e' + (i + 2) }] } })) });
		await sent;
		expect(tab.accounts.length).toBe(10);
		expect(tab.error).toBe(count === 9 ? '' : 'Not sent as user9, user10: 10 accounts at most go together. Choose one to send as it.');
	}
});

test('a refused change is not sent without a word', async () => {
	const tab = fromExchange();
	tab.apply(edit('1'));
	await drafted();
	tab.apply(edit('2'));
	(await asked('draft')).refuse(new CallError('edit 2: no such parameter', 400));
	await turn();
	expect(tab.edits.length).toBe(1);
	expect(tab.refused).toBe(1);

	await tab.send();
	expect(daemon.waiting.length).toBe(0);
	expect(tab.error).toBe('Not sent, since this change was refused: no such parameter. Send again to do without it.');
	const again = tab.send();
	const { request, answer } = await asked('replay');
	expect(request.edits?.length).toBe(1);
	answer({ exchanges: [{ id: 'e2' }] });
	await again;
	expect(tab.sends).toEqual(['e2']);
});

test('undo gives back what was before, one change after the other', async () => {
	const tab = fromExchange();
	tab.apply(edit('1'));
	await drafted();
	tab.write('GET /typed');
	tab.write('GET /typed more');
	await vi.advanceTimersByTimeAsync(300);
	await drafted();
	(await asked('draft')).answer({ request: { text: 'GET /' } }); // the original, once
	await turn();
	expect(tab.raw?.text).toBe('GET /typed more');

	tab.undo(); // what was typed in one go
	await drafted();
	expect(tab.raw).toBe(undefined);
	expect(tab.edits.map((e) => e.value)).toEqual(['1']);
	tab.undo();
	await drafted();
	expect(tab.edits).toEqual([]);
	tab.undo();
	await turn();
	expect(daemon.waiting.length).toBe(0);
});

test('what was typed leaves with a send that does not wait for it', async () => {
	const tab = new Tab();
	tab.target = 'http://lab.test';
	tab.write('GET /new');
	const sent = tab.send();
	await drafted();
	const { request, answer } = await asked('send');
	expect(request.raw?.text).toBe('GET /new');
	answer({ exchanges: [{ id: 'e7' }] });
	await sent;
	expect(tab.from).toBe('e7'); // the next ones are its replays
	expect([tab.shown, tab.dirty]).toEqual(['e7', false]);
});

test('one send at a time, and one that is cancelled is still to send', async () => {
	const tab = fromExchange();
	tab.apply(edit('1'));
	await drafted();
	const sent = tab.send();
	const { refuse } = await asked('replay');
	await tab.send();
	expect(daemon.waiting.length).toBe(0);
	tab.sending!.abort();
	refuse(new Error('aborted'));
	await sent;
	expect(tab.error).toBe('Cancelled. What had left is in the history.');
	expect([tab.dirty, tab.sending]).toEqual([true, undefined]);
});

test('an account goes only where its secrets may', async () => {
	const tab = fromExchange();
	tab.as = everyone;
	project.identities = [{ name: 'bob', hosts: ['lab.test'] }, { name: 'eve', hosts: ['other.test'] }] as never;
	const sent = tab.send();
	const { request, answer } = await asked('replay');
	expect(request.as).toEqual(['bob', 'anonymous']);
	answer({
		accounts: [
			{ name: 'bob', replay: { exchanges: [{ id: 'e2' }], as: { name: 'bob' }, comparison: { same_body: true } } },
			{ name: 'anonymous', error: { message: 'timeout', exchanges: ['e3'] } }
		]
	});
	await sent;
	expect(tab.accounts.map((a) => [a.name, a.id, a.same, a.error])).toEqual([['bob', 'e2', true, undefined], ['anonymous', 'e3', undefined, 'timeout']]);
	expect(tab.sends).toEqual(['e3', 'e2']);
	expect(tab.said).toEqual({ e2: { as: { name: 'bob' }, lost: undefined } });
});

test('the open requests come back with the page, those of the project alone', async () => {
	const stored = new Map<string, string>();
	vi.stubGlobal('sessionStorage', { getItem: (k: string) => stored.get(k) ?? null, setItem: (k: string, v: string) => stored.set(k, v) });
	try {
		const exchange = { id: 'e1', scheme: 'http', host: 'lab.test', port: 80, method: 'GET', path: '/' } as never;
		repeater.load('one');
		const tab = repeater.open(exchange);
		expect(repeater.open(exchange)).toBe(tab);
		await drafted();
		await drafted(); // the original
		expect(repeater.open(exchange, 'bob')).not.toBe(tab); // for another account
		await drafted();
		await drafted();
		repeater.close(repeater.current!);
		tab.apply(edit('1'));
		await drafted();
		expect(repeater.open(exchange)).not.toBe(tab); // it is no longer that of the exchange
		repeater.close(repeater.current!);
		expect(repeater.current).toBe(tab);

		repeater.load('two');
		expect(repeater.tabs).toEqual([]);
		repeater.load('one');
		expect(repeater.tabs.map((t) => [t.from, t.edits.length, t.dirty])).toEqual([['e1', 1, true]]);
		expect(repeater.current).toBe(repeater.tabs[0]);
	} finally {
		vi.unstubAllGlobals();
	}
});

test('what was written elsewhere is a replay of what left in its place', async () => {
	const tab = new Tab();
	tab.raw = { text: 'GET /typed' };
	tab.target = 'http://lab.test';
	repeater.take(tab, 'e9');
	await drafted();
	await drafted(); // the original
	expect([repeater.current, tab.shown]).toEqual([tab, 'e9']);
	tab.setProtocol('h2');
	const { request, answer } = await asked('draft');
	expect(request).toMatchObject({ raw: { text: 'GET /typed' }, from: 'http/1.1', protocol: 'h2' });
	answer({ request: { text: 'HTTP/2' } });
	const sent = tab.send();
	const send = await asked('replay');
	expect(send.request).toMatchObject({ id: 'e9', raw: { text: 'HTTP/2' }, protocol: 'h2' });

	const signal = tab.sending!.signal;
	const next = repeater.blank(); // to the same target
	expect([next.target, next.raw?.text]).toEqual(['http://lab.test', 'GET / HTTP/1.1\r\nHost: lab.test\r\n\r\n']);
	repeater.close(tab);
	expect(signal.aborted).toBe(true);
	send.refuse(new Error('aborted'));
	await sent;
});

test('a storage that is full, or written by another version, stops nothing', async () => {
	const full = () => {
		throw new DOMException('full', 'QuotaExceededError');
	};
	vi.stubGlobal('sessionStorage', { getItem: () => '{"tabs":3}', setItem: full });
	try {
		repeater.load('three');
		expect([repeater.tabs, repeater.current]).toEqual([[], undefined]);
		const tab = repeater.blank();
		await drafted();
		tab.write('GET /typed');
		const sent = tab.send();
		await drafted();
		(await asked('send')).answer({ exchanges: [{ id: 'e1' }] });
		await sent;
		expect([tab.shown, tab.error]).toEqual(['e1', '']);
	} finally {
		vi.unstubAllGlobals();
	}
});

test('bytes in which no request is found say how the connection ended', async () => {
	const tab = new Tab();
	tab.write('nothing');
	const sent = tab.send();
	await drafted();
	(await asked('send')).answer({ exchanges: [], connections: [{ outcome: 'timeout' }] });
	await sent;
	expect([tab.error, tab.sends]).toEqual(['No request was found in these bytes. The connection ended: timeout', []]);
});

test('a request that is undone after its send is still to send', async () => {
	const tab = fromExchange();
	tab.apply(edit('1'));
	await drafted();
	const sent = tab.send();
	(await asked('replay')).answer({ exchanges: [{ id: 'e2' }] });
	await sent;
	expect(tab.dirty).toBe(false);
	tab.undo();
	await drafted();
	expect([tab.edits, tab.dirty]).toEqual([[], true]);
});

test('what is typed right after an undo can be undone', async () => {
	const tab = fromExchange();
	tab.raw = { text: 'GET /a' };
	tab.write('GET /ab');
	tab.undo();
	await drafted();
	expect(tab.raw?.text).toBe('GET /a');
	tab.write('GET /ac');
	expect(tab.past.length).toBe(1);
});
