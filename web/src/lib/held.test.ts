import { beforeEach, expect, test, vi } from 'vitest';
import type { HoldEvent } from './types.js';

interface Hold {
	asked: object;
	say: (e: unknown) => void;
	end: () => void;
	fail: (e: Error) => void;
	signal: AbortSignal;
}

interface Asked {
	name: string;
	request: { id?: string; raw?: { text: string } };
	answer: (m: unknown) => void;
	refuse: (e: Error) => void;
}

// The daemon, which says what is held and answers when the test says so.
const daemon = vi.hoisted(() => ({ holds: [] as Hold[], waiting: [] as Asked[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {
		constructor(message: string, readonly status: number) {
			super(message);
		}
	},
	call: (name: string, request: never) => new Promise((answer, refuse) => daemon.waiting.push({ name, request, answer, refuse })),
	stream: (_: string, asked: object, say: (e: unknown) => void, signal: AbortSignal) => new Promise<void>((end, fail) => daemon.holds.push({ asked, say, end, fail, signal }))
}));

const stored = new Map<string, string>([['voight-held', '{"host":"lab.test"}']]);
vi.stubGlobal('sessionStorage', { getItem: (k: string) => stored.get(k) ?? null, setItem: (k: string, v: string) => stored.set(k, v) });

const { CallError } = await import('./api.js');
const { project } = await import('./project.svelte.js');
const { held } = await import('./held.svelte.js');

const turn = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
};

const say = (e: Partial<HoldEvent>) => daemon.holds.at(-1)!.say(e);

/** A request of the browser stops, and leaves by itself after so many seconds. */
async function stops(id: string, seconds = 60) {
	const at = (s: number) => new Date(Date.parse('2020-01-01T00:00:00Z') + s * 1000).toISOString(); // on another clock
	say({ held: { id, since: at(0), now: at(0), until: at(seconds), scheme: 'http', host: 'lab.test', port: 80, protocol: 'http/1.1', method: 'GET', path: '/' + id, request: { text: 'GET /' + id } } });
	await answer('draft', { request: { text: 'GET /' + id } });
	return held.waiting.at(-1)!.tab;
}

/** Answers the oldest question, which has this name. */
async function answer(name: string, m: unknown = {}) {
	await turn();
	const asked = daemon.waiting.shift()!;
	expect(asked?.name).toBe(name);
	if (m instanceof Error) asked.refuse(m);
	else asked.answer(m);
	await turn();
	return asked.request;
}

beforeEach(() => {
	held.stop();
	held.current = '';
	daemon.waiting.length = 0;
	project.name = 'one';
});

test('the last request that left is one of its project', () => {
	held.start();
	say({ left: { id: 'h1', exchange: 'e12' } });
	expect(held.last?.exchange).toBe('e12');
	project.name = 'two'; // which has another e12
	expect(held.last).toBeUndefined();
	say({ left: { id: 'h2', exchange: 'e13' } }); // said late
	expect(held.last).toBeUndefined();
	project.name = 'one';
	expect(held.last?.exchange).toBe('e13');
});

test('a request leaves as it was, or as it was written', async () => {
	held.start();
	await stops('h1');
	held.release(false);
	expect(await answer('release')).toEqual({ id: 'h1', raw: undefined });
	const tab = await stops('h2');
	held.current = 'h2';
	tab.write('GET /typed');
	held.release(true);
	await answer('draft', { request: { text: 'GET /typed' } });
	expect(await answer('release')).toEqual({ id: 'h2', raw: { text: 'GET /typed' } });
	expect(held.sending).toBe(false);
	held.pass(); // all of them, whatever was written
	expect([await answer('release'), await answer('release')]).toEqual([{ id: 'h1' }, { id: 'h2' }]);
});

test('a request whose change is refused waits, and says why', async () => {
	held.start();
	const tab = await stops('h1');
	tab.apply({ op: 'remove', part: 'query', name: 'id' });
	await answer('draft', new CallError('edit 1: no such parameter', 400));
	await held.release(true);
	expect(daemon.waiting).toEqual([]);
	expect(tab.error).toMatch(/^Not sent, since this change was refused: no such parameter/);
	expect(held.waiting.length).toBe(1);

	held.release(true);
	await answer('release', new CallError('these bytes are no request', 400));
	expect([tab.error, held.sending]).toEqual(['these bytes are no request', false]);
});

test('what was written too late is given back, once', async () => {
	held.start();
	const tab = await stops('h1');
	await stops('h2');
	tab.write('GET /typed');
	say({ left: { id: 'h1', expired: true, exchange: 'e1' } });
	expect(held.waiting.map((w) => w.request.id)).toEqual(['h2']);
	expect(held.takeUnsent()).toBe(tab);
	expect([held.last?.exchange, held.takeUnsent()]).toEqual(['e1', undefined]);
	say({ left: { id: 'h2', expired: true, exchange: 'e2' } }); // nobody wrote in this one
	expect(held.takeUnsent()).toBeUndefined();
	(await stops('h3')).write('GET /typed');
	say({ left: { id: 'h3', exchange: 'e3' } }); // and this one was sent
	expect(held.takeUnsent()).toBeUndefined();
});

test('the first to leave is told by the clock of the page', async () => {
	vi.useFakeTimers({ now: 5000 });
	try {
		held.start();
		await stops('h1', 60);
		await stops('h2', 10);
		expect([held.shown?.request.id, held.first?.request.id, held.first?.until, held.first?.wait]).toEqual(['h1', 'h2', 15000, 10000]);
	} finally {
		vi.useRealTimers();
	}
});

test('what to hold is kept for the page, and asked for again when it changes', () => {
	expect(held.when).toEqual({ host: 'lab.test' }); // from the storage
	held.start();
	const { signal } = daemon.holds.at(-1)!;
	const before = daemon.holds.length;
	held.set({ host: 'lab.test' }); // the same
	expect(daemon.holds.length).toBe(before);
	held.set({ host: '', method: 'POST' });
	expect(signal.aborted).toBe(true);
	expect([daemon.holds.length, daemon.holds.at(-1)!.asked]).toEqual([before + 1, { method: 'POST' }]);
	expect(JSON.parse(stored.get('voight-held')!)).toEqual({ host: '', method: 'POST' });
	held.stop();
	held.set({ method: '' });
	expect(daemon.holds.length).toBe(before + 1);
});

test('a hold that ends says so, but for one that the page ends', async () => {
	held.start();
	await stops('h1');
	daemon.holds.at(-1)!.end();
	await turn();
	expect([held.on, held.waiting, held.error]).toEqual([false, [], 'Nothing is held any more: Voight stopped, or the project changed.']);
	held.start();
	expect(held.error).toBe('');
	daemon.holds.at(-1)!.fail(new CallError('another page holds the requests', 409));
	await turn();
	expect([held.on, held.error]).toEqual([false, 'another page holds the requests']);

	const page = new EventTarget();
	vi.stubGlobal('addEventListener', page.addEventListener.bind(page));
	held.follow(new AbortController().signal);
	held.start();
	const { signal, fail } = daemon.holds.at(-1)!;
	page.dispatchEvent(new Event('pagehide'));
	expect(signal.aborted).toBe(true);
	fail(new Error('aborted'));
	await turn();
	expect([held.on, held.error]).toEqual([false, '']);
});
