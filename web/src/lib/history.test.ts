import { beforeEach, expect, test, vi } from 'vitest';
import type { Exchange } from './types.js';

const daemon = vi.hoisted(() => ({ asked: [] as object[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	call: (_: string, request: object) => (daemon.asked.push(request), Promise.resolve({ exchanges: [] }))
}));

const { history } = await import('./history.svelte.js');

const keys = () => history.rows.map((r) => r.key);

beforeEach(() => {
	history.selected = '';
	history.unfolded = [];
	// Two of a sequence, one alone, and one whose sequence has no other.
	history.all = [['e5', 's2'], ['e4', 's2'], ['e3'], ['e2', 's1']].map(([id, sequence]) => ({ id, sequence }) as Exchange);
});

test('the exchanges of a sequence take one row, until it is unfolded', () => {
	expect(keys()).toEqual(['s2', 'e3', 'e2']);
	history.fold('s2');
	expect(keys()).toEqual(['s2', 'e5', 'e4', 'e3', 'e2']);
	history.fold('s2');
	expect(keys()).toEqual(['s2', 'e3', 'e2']);
	history.select('e4'); // from elsewhere: its row has to be seen
	expect(keys()).toEqual(['s2', 'e5', 'e4', 'e3', 'e2']);
});

test('the arrows go from one exchange to the next, and stop at the ends', () => {
	const step = (by: 1 | -1) => (history.step(by), history.selected);
	expect([step(1), step(1), step(1), step(-1), step(-1)]).toEqual(['e3', 'e2', 'e2', 'e3', 'e3']);
	history.fold('s2');
	expect([step(-1), step(-1), step(-1)]).toEqual(['e4', 'e5', 'e5']);
});

test('each status asks its own question', async () => {
	for (const [status, question] of [['4xx', { status: ['4xx'] }], ['not-sent', { not_sent: true }], ['callback', { callback: true }], ['', {}]] as const) {
		history.set({ status });
		for (let i = 0; i < 20; i++) await Promise.resolve();
		expect(daemon.asked.at(-1)).toEqual({ limit: 200, ...question });
	}
});
