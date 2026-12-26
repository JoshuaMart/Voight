import { beforeEach, describe, expect, test, vi } from 'vitest';

interface Asked {
	name: string;
	request: { limit: number; before?: string; host?: string };
	answer: (m: unknown) => void;
	refuse: (e: Error) => void;
}

// The daemon, which answers when the test says so.
const daemon = vi.hoisted(() => ({ waiting: [] as Asked[], changed: (_: string) => {} }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	isRefused: () => false,
	watch: (changed: (project: string) => void) => ((daemon.changed = changed), new Promise(() => {})),
	call: (name: string, request: never, signal?: AbortSignal) => {
		if (name === 'configure' || name === 'proxy') return Promise.resolve({});
		return new Promise((answer, refuse) => {
			daemon.waiting.push({ name, request, answer, refuse });
			signal?.addEventListener('abort', () => refuse(new Error('aborted')));
		});
	}
}));

const { CallError } = await import('./api.js');
const { history } = await import('./history.svelte.js');
const { project } = await import('./project.svelte.js');
const { sequences } = await import('./sequences.svelte.js');

const turn = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
};

const lists = [
	{ name: 'history', call: 'search', key: 'exchanges', page: 200, most: 1000, all: () => history.all, older: () => history.older(), refresh: () => history.refresh(), reset: () => daemon.changed('p' + ++opened), error: () => history.error },
	{ name: 'sequences', call: 'sequences', key: 'sequences', page: 100, most: 500, all: () => sequences.all, older: () => sequences.older(), refresh: () => sequences.refresh(), reset: () => (sequences.reset(), void sequences.refresh()), error: () => sequences.error }
];

let opened = 0;
vi.stubGlobal('document', { hidden: false, addEventListener: () => {}, removeEventListener: () => {} });
project.follow(new AbortController().signal);

describe.each(lists)('the list of $name', ({ call, key, page, most, all, older, refresh, reset, error }) => {
	/** Answers the oldest question, for a project with so many. The last one is the first of the list. */
	async function answer(count: number, project = 'x') {
		await turn();
		const { name, request, answer } = daemon.waiting.shift()!;
		expect(name).toBe(call);
		const from = request.before ? Number(request.before.slice(1)) - 1 : count;
		const end = Math.max(from - request.limit, 0);
		const found = Array.from({ length: from - end }, (_, i) => ({ id: project + (from - i), host: 'lab.test', actor: 'owner', statuses: {} }));
		answer({ [key]: found, before: end > 0 ? project + (end + 1) : undefined });
		await turn();
		return request;
	}
	const ids = () => all().map((x) => Number(x.id.slice(1)));
	const from = (first: number, last = 1) => Array.from({ length: first - last + 1 }, (_, i) => first - i);

	beforeEach(async () => {
		await turn();
		reset();
		await turn();
		while (daemon.waiting.length) await answer(0);
	});

	test('reads on, up to the first one', async () => {
		refresh();
		expect(await answer(2.5 * page)).toMatchObject({ limit: page });
		expect(all().length).toBe(page);
		older();
		older(); // one at a time
		expect(await answer(2.5 * page)).toMatchObject({ limit: page, before: 'x' + (1.5 * page + 1) });
		older();
		await answer(2.5 * page);
		expect(ids()).toEqual(from(2.5 * page));
		older();
		await turn();
		expect(daemon.waiting.length).toBe(0);
	});

	test('reads again all that is listed', async () => {
		refresh();
		await answer(2 * page + 10);
		older();
		await answer(2 * page + 10);
		refresh();
		expect((await answer(2 * page + 13)).limit).toBe(2 * page);
		// What came at the top pushed nothing out.
		expect(ids()).toEqual(from(2 * page + 13, 11));
		older();
		await answer(2 * page + 13);
		expect(ids()).toEqual(from(2 * page + 13));
	});

	test('keeps those older than what one answer has, and reads on from there', async () => {
		const count = most + 3 * page;
		refresh();
		await answer(count);
		while (all().length < most + page) {
			older();
			await answer(count);
		}
		refresh();
		expect((await answer(count + 5)).limit).toBe(most);
		expect(ids()).toEqual(from(count + 5, 2 * page + 1));
		older();
		expect((await answer(count + 5)).before).toBe('x' + (2 * page + 1));
	});

	test('reads once more for all that changed during a read', async () => {
		refresh();
		refresh();
		refresh();
		await turn();
		expect(daemon.waiting.length).toBe(1);
		await answer(3);
		expect(daemon.waiting.length).toBe(1);
		await answer(5);
		expect(ids()).toEqual(from(5));
		expect(daemon.waiting.length).toBe(0);
	});

	test('reads again what changed while older ones were read', async () => {
		refresh();
		await answer(page + 5);
		older();
		refresh();
		await turn();
		expect(daemon.waiting.length).toBe(1);
		await answer(page + 5);
		expect((await answer(page + 7)).before).toBeUndefined();
		expect(ids()).toEqual(from(page + 7));
	});

	test('has nothing of another project that opened during a read', async () => {
		refresh();
		await answer(page + 5);
		older();
		await turn();
		reset();
		expect(all()).toEqual([]);
		await answer(page + 5); // too late
		await answer(2, 'y');
		expect(all().map((x) => x.id)).toEqual(['y2', 'y1']);
		older();
		await turn();
		expect(daemon.waiting.length).toBe(0);
	});

	test('says why it could not be read, until it can', async () => {
		refresh();
		await answer(3);
		refresh();
		await turn();
		daemon.waiting.shift()!.refuse(new CallError('the disk is full', 500));
		await turn();
		expect(error()).toBe('the disk is full');
		expect(ids()).toEqual(from(3));
		refresh();
		await answer(4);
		expect(error()).toBe('');
	});
});

test('another filter does not wait for the answer to the one before', async () => {
	history.refresh();
	history.set({ host: 'a.test' });
	await turn();
	expect(daemon.waiting.map((w) => w.request.host)).toEqual([undefined, 'a.test']);
	daemon.waiting[0].answer({ exchanges: [{ id: 'e1', host: 'b.test', actor: 'owner' }] });
	await turn();
	expect([history.loaded, history.all]).toEqual([false, []]);
	daemon.waiting[1].answer({ exchanges: [{ id: 'e2', host: 'a.test', actor: 'owner' }] });
	await turn();
	expect(history.all.map((e) => e.id)).toEqual(['e2']);
	expect(history.hosts).not.toContain('b.test');
});
