import { beforeEach, expect, test, vi } from 'vitest';
import type { Draft, Edit } from './types.js';

interface Asked {
	name: string;
	request: { raw?: { text: string }; edits?: Edit[]; as?: string[] };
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
const { history } = await import('./history.svelte.js');
const { everyone, Tab } = await import('./repeater.svelte.js');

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
	history.identities = [];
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
		history.identities = Array.from({ length: count }, (_, i) => ({ name: 'user' + i, hosts: ['lab.test'] })) as never;
		const sent = tab.send();
		const { request, answer } = await asked('replay');
		expect(request.as?.length).toBe(10);
		answer({ accounts: request.as!.map((name, i) => ({ name, replay: { exchanges: [{ id: 'e' + (i + 2) }] } })) });
		await sent;
		expect(tab.accounts.length).toBe(10);
		expect(tab.error).toBe(count === 9 ? '' : 'Not sent as user9, user10: 10 accounts at most go together. Choose one to send as it.');
	}
});
