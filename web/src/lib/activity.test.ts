import { expect, test, vi } from 'vitest';
import type { Call, Interaction } from './types.js';

// The daemon, which answers when the test says so.
const daemon = vi.hoisted(() => ({ waiting: [] as { request: object; answer: (m: unknown) => void }[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	call: (_: string, request: object) => new Promise((answer) => daemon.waiting.push({ request, answer }))
}));

const { activity, exchangeOf } = await import('./activity.svelte.js');

const at = (second: number) => new Date(second * 1000).toISOString();
const calls = (...seconds: number[]) => seconds.map((s) => ({ id: 'c' + s, at: at(s) }) as Call);
const callbacks = (...seconds: number[]) => seconds.map((s) => ({ id: 'i' + s, at: at(s) }) as Interaction);

async function answer(m: object) {
	daemon.waiting.shift()!.answer({ agents: [], ...m });
	for (let i = 0; i < 20; i++) await Promise.resolve();
}

test('a callback stands at its own time, and stays there when the calls are read again', async () => {
	activity.open('bot');
	await answer({ calls: calls(40, 30), callbacks: callbacks(35), before: 'c30' });
	activity.older();
	await answer({ calls: calls(20, 10), callbacks: callbacks(25, 5) });
	expect(activity.lines.map((l) => l.key)).toEqual(['c40', 'i35', 'c30', 'i25', 'c20', 'c10', 'i5']);

	activity.refresh();
	await answer({ calls: calls(50, 40, 30), callbacks: callbacks(60, 35), before: 'c30' });
	expect(activity.lines.map((l) => l.key)).toEqual(['i60', 'c50', 'c40', 'i35', 'c30', 'i25', 'c20', 'c10', 'i5']);
});

test('a line opens the exchange that it made, or else the one that it is about', () => {
	const of = (call: Partial<Call>) => exchangeOf({ key: '', at: '', call: call as Call });
	expect(of({ about: 'e1', exchanges: [{ id: 'e2' }, { id: 'e3' }] as never })).toBe('e2');
	expect([of({ about: 'e1' }), of({ about: 's1' }), of({})]).toEqual(['e1', '', '']);
	expect(exchangeOf({ key: '', at: '', callback: { exchange: 'e4' } as Interaction })).toBe('e4');
});
