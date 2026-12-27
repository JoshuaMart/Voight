// @vitest-environment effects

import { afterEach, expect, test, vi } from 'vitest';
import type { Exchange } from './types.js';

const daemon = vi.hoisted(() => ({ exchanges: {} as Record<string, object>, asked: [] as string[], late: undefined as Promise<void> | undefined, changed: (_: string) => {} }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	isRefused: () => false,
	watch: (changed: (project: string) => void) => ((daemon.changed = changed), new Promise(() => {})),
	raw: async (id: string) => (daemon.asked.push('raw ' + id), await daemon.late, { data: new TextEncoder().encode(`GET /${id} HTTP/1.1\r\n\r\n`) }),
	call: async (name: string, r: { id: string; view?: string; side: string }) => {
		if (name !== 'read') return {};
		daemon.asked.push([r.id, r.side, r.view].filter(Boolean).join(' '));
		if (!daemon.exchanges[r.id]) throw new Error('no such exchange');
		const part = { head: { content: { text: r.view + ' of ' + r.id } }, body: { content: { text: r.view + ' of ' + r.id } } };
		return { exchange: { id: r.id, ...daemon.exchanges[r.id] }, request: part, response: part };
	}
}));

const { changesOf } = await import('./change.js');
const { Shown } = await import('./exchange.svelte.js');
const { project } = await import('./project.svelte.js');

vi.stubGlobal('document', Object.assign(new EventTarget(), { hidden: false }));
project.follow(new AbortController().signal);

/** What was asked since the last time. */
async function asked() {
	for (let i = 0; i < 50; i++) await Promise.resolve();
	return daemon.asked.splice(0);
}

let leave = () => {};
afterEach(() => leave());

function show(id: () => string) {
	let shown!: InstanceType<typeof Shown>;
	leave = $effect.root(() => {
		shown = new Shown(id);
	});
	return shown;
}

test('the bytes are read again only when the exchange changed', async () => {
	daemon.exchanges = { e1: { status: 200, response_size: 5 } satisfies Partial<Exchange> };
	await asked();
	daemon.changed('one');
	const shown = show(() => 'e1');
	expect(await asked()).toEqual(['e1', 'e1 request head', 'e1 request body', 'e1 response head', 'e1 response body']);
	expect(shown.response.body?.content?.text).toBe('body of e1');
	daemon.changed('one');
	expect(await asked()).toEqual(['e1']);
	daemon.exchanges.e1 = { status: 200, response_size: 9 };
	daemon.changed('one');
	expect((await asked()).length).toBe(5);
});

test('an exchange that cannot be read leaves nothing of the one before', async () => {
	daemon.exchanges = { e1: {} };
	let id = $state('e1');
	const shown = show(() => id);
	await asked();
	expect([shown.reading?.exchange.id, shown.error]).toEqual(['e1', '']);
	id = 'e2';
	await asked();
	expect([shown.reading, shown.error]).toEqual([undefined, 'no such exchange']);
});

test('what comes too late does not take the place of the next exchange', async () => {
	daemon.exchanges = { e3: { base: 'e1' }, e4: {} };
	let answer = () => {};
	daemon.late = new Promise((done) => (answer = done));
	let id = $state('e3');
	const shown = show(() => id);
	await asked();
	id = 'e4';
	await asked();
	answer();
	daemon.late = undefined;
	await asked();
	expect([shown.reading?.exchange.id, shown.request.body?.content?.text, shown.marks]).toEqual(['e4', 'body of e4', []]);
});

test('what a replay changed is read once, and again in another project', async () => {
	daemon.exchanges = { e2: { base: 'e1' } };
	const shown = show(() => 'e2');
	expect((await asked()).filter((x) => x.startsWith('raw'))).toEqual(['raw e1', 'raw e2']);
	expect(shown.marks).toEqual(['/e2']);
	await changesOf('e2', 'e1');
	expect(await asked()).toEqual([]);
	leave();
	daemon.changed('two'); // whose e2 is another one
	await changesOf('e2', 'e1');
	expect(await asked()).toEqual(['raw e1', 'raw e2']);
});

test('an exchange of another project that looks the same is read', async () => {
	daemon.exchanges = { e1: { at: '2020-01-01T00:00:00Z', status: 200, response_size: 5 } };
	let id = $state('e1');
	show(() => id);
	expect((await asked()).length).toBe(5);
	id = ''; // as the page of the held requests does when the project changes
	await asked();
	daemon.exchanges = { e1: { at: '2020-01-02T00:00:00Z', status: 200, response_size: 5 } };
	id = 'e1';
	expect((await asked()).length).toBe(5);
});
