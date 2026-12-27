import { afterEach, expect, test, vi } from 'vitest';
import { call, CallError, isRefused, stream, takeToken } from './api.js';

afterEach(() => void vi.unstubAllGlobals());

/** The daemon, which gives one answer to all. Returns what it was asked. */
function daemon(answer: () => Response) {
	const asked = vi.fn(async (_url: string, _init: RequestInit) => answer());
	vi.stubGlobal('fetch', asked);
	return asked;
}

test('events are read whole, wherever the connection cuts them', async () => {
	const data = new TextEncoder().encode('data: {"project":"caf\u00e9"}\n\ndata: {"project":"two"}\n\n');
	for (const size of [1, 7, data.length]) {
		const pieces = Array.from({ length: Math.ceil(data.length / size) }, (_, i) => data.slice(i * size, (i + 1) * size));
		daemon(() => new Response(new ReadableStream({ start: (c) => (pieces.forEach((p) => c.enqueue(p)), c.close()) })));
		const events: unknown[] = [];
		await stream('events', {}, (e) => events.push(e), new AbortController().signal);
		expect(events).toEqual([{ project: 'caf\u00e9' }, { project: 'two' }]);
	}
});

test('a refusal says why, in both of its forms', async () => {
	const refused = async (status: number, text: string) => {
		daemon(() => new Response(text, { status }));
		return call('send').catch((e: CallError) => e) as Promise<CallError>;
	};
	const unsent = await refused(422, '{"error":{"message":"not sent: out of scope","exchanges":["e4"]}}');
	expect([unsent.message, unsent.status, unsent.exchanges, isRefused(unsent)]).toEqual(['not sent: out of scope', 422, ['e4'], false]);
	const unknown = await refused(401, 'the token is wrong\n');
	expect([unknown.message, unknown.exchanges, isRefused(unknown)]).toEqual(['the token is wrong', [], true]);
});

test('the token leaves the address, and the browser keeps it', async () => {
	const stored = new Map<string, string>();
	const address = { hash: '#token=first', pathname: '/sitemap', search: '?a=1' };
	const replaceState = vi.fn();
	vi.stubGlobal('localStorage', { getItem: (k: string) => stored.get(k) ?? null, setItem: (k: string, v: string) => stored.set(k, v) });
	vi.stubGlobal('location', address);
	vi.stubGlobal('history', { state: null, replaceState });
	expect(takeToken()).toBe(true);
	expect(replaceState).toHaveBeenCalledExactlyOnceWith(null, '', '/sitemap?a=1');

	address.hash = ''; // the page is loaded again
	expect(takeToken()).toBe(false);
	const asked = daemon(() => Response.json({}));
	await call('configure');
	expect(asked.mock.calls[0][1].headers).toMatchObject({ Authorization: 'Bearer first' });

	stored.set([...stored.keys()][0], 'second'); // by another tab
	expect(takeToken()).toBe(true);
});
