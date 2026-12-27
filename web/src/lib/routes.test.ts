import { beforeEach, expect, test, vi } from 'vitest';
import type { Route, Sitemap } from './types.js';

// The daemon, which answers when the test says so.
const daemon = vi.hoisted(() => ({ waiting: [] as { request: { from?: number; limit: number; not_tried?: string; probed?: boolean }; answer: (m: unknown) => void; refuse: (e: Error) => void }[], changed: (_: string) => {} }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	isRefused: () => false,
	watch: (changed: (project: string) => void) => ((daemon.changed = changed), new Promise(() => {})),
	call: (_: string, request: never, signal?: AbortSignal) =>
		new Promise((answer, refuse) => {
			daemon.waiting.push({ request, answer, refuse });
			signal?.addEventListener('abort', () => refuse(new Error('aborted')));
		})
}));

const { project } = await import('./project.svelte.js');
const { sitemap } = await import('./sitemap.svelte.js');

const route = (i: number): Route => ({
	example: 'e' + i, scheme: 'https', host: 'lab.test', port: 443, method: 'GET', path: '/r' + i, exchanges: 1, called: [], replays: 0, parameters: [], parameter_count: 0, not_tried: 0
});

/** Answers the oldest question, for a project with so many routes. */
async function answer(count: number) {
	const { request, answer } = daemon.waiting.shift()!;
	const from = request.from ?? 0;
	const end = Math.min(from + request.limit, count);
	const routes = Array.from({ length: end - from }, (_, i) => route(from + i));
	answer({ routes, count, next: end < count ? end : undefined, coverage: { routes: count } } as unknown as Sitemap);
	for (let i = 0; i < 10; i++) await Promise.resolve();
}

beforeEach(() => {
	vi.useFakeTimers();
	sitemap.reset();
	daemon.waiting.length = 0;
});

test('the traffic does not keep the routes from coming', async () => {
	for (let i = 0; i < 5; i++) {
		sitemap.refresh();
		await vi.advanceTimersByTimeAsync(250);
	}
	expect(daemon.waiting.length).toBe(1);
	await answer(3);
	expect(sitemap.loaded).toBe(true);
	expect(sitemap.routes.length).toBe(3);
});

test('a long list stays whole when the project changes', async () => {
	sitemap.refresh();
	await answer(1800);
	while (sitemap.routes.length < 1800) {
		sitemap.more();
		await answer(1800);
	}
	sitemap.refresh();
	while (daemon.waiting.length) await answer(1801);
	expect(sitemap.routes.length).toBeGreaterThanOrEqual(1800);
	expect(new Set(sitemap.routes.map((r) => r.path)).size).toBe(sitemap.routes.length);
});

test('a route that a change pushed to the next page is listed once', async () => {
	sitemap.refresh();
	await answer(501);
	sitemap.more();
	daemon.waiting.shift()!.answer({ routes: [route(499), route(500)], count: 502, coverage: { routes: 502 } });
	await vi.advanceTimersByTimeAsync(0);
	expect(sitemap.routes.slice(-2).map((r) => r.path)).toEqual(['/r499', '/r500']);
	expect(sitemap.routes.length).toBe(501);
});

test('what changes while an answer comes is read once it is there, after a pause', async () => {
	sitemap.follow();
	sitemap.follow();
	sitemap.follow();
	expect(daemon.waiting.length).toBe(1);
	await answer(3);
	expect(daemon.waiting.length).toBe(0);
	await vi.advanceTimersByTimeAsync(1500);
	expect(daemon.waiting.length).toBe(1);
	await answer(4);
	expect(sitemap.routes.length).toBe(4);
});

test('another question does not wait for the answer to the one before', async () => {
	sitemap.refresh();
	sitemap.set({ left: 'route' });
	await vi.advanceTimersByTimeAsync(0);
	expect(daemon.waiting.map((w) => w.request.not_tried)).toEqual([undefined, 'route']);
	await answer(9); // too late
	expect(sitemap.loaded).toBe(false);
	await answer(2);
	expect(sitemap.routes.length).toBe(2);
});

test('a filter stays as long as the project does', async () => {
	vi.stubGlobal('document', { hidden: false, addEventListener: () => {}, removeEventListener: () => {} });
	project.follow(new AbortController().signal);
	await vi.advanceTimersByTimeAsync(0);
	daemon.changed('first');
	sitemap.set({ left: 'route' });
	daemon.changed('first');
	expect(sitemap.asked.left).toBe('route');
	daemon.changed('second');
	expect(sitemap.asked.left).toBe('');
	vi.unstubAllGlobals();
});

test('an answer about another project is not shown', async () => {
	sitemap.refresh();
	sitemap.open('e1');
	const [routes, one] = daemon.waiting.splice(0);
	sitemap.reset(); // as the project that opens does
	routes.answer({ routes: [route(1)], count: 1, coverage: { routes: 1 } });
	one.answer({ route: route(1) });
	await vi.advanceTimersByTimeAsync(0);
	expect([sitemap.loaded, sitemap.routes, sitemap.shown]).toEqual([false, [], undefined]);
});

test('a correction says why it was refused, or reads the routes again', async () => {
	const refused = sitemap.correct({ split: 'e1' });
	daemon.waiting.shift()!.refuse(new Error('e1 has no number to split'));
	expect(await refused).toBe('e1 has no number to split');
	expect(daemon.waiting).toEqual([]);
	const done = sitemap.correct({ merge: ['e1', 'e2'] });
	await answer(0); // that of the correction
	await answer(1);
	expect([await done, sitemap.routes.length]).toEqual(['', 1]);
});

test('those set apart are asked for alone', () => {
	sitemap.set({ left: 'probed' });
	expect(daemon.waiting[0].request).toMatchObject({ probed: true });
	expect(daemon.waiting[0].request.not_tried).toBeUndefined();
});
