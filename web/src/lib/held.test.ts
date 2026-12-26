import { expect, test, vi } from 'vitest';
import type { HoldEvent } from './types.js';

// The daemon, which says what is held when the test says so.
const daemon = vi.hoisted(() => ({ say: (_: unknown) => {} }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	call: () => new Promise(() => {}),
	stream: (_: string, __: unknown, take: (e: unknown) => void) => ((daemon.say = take), new Promise(() => {}))
}));

const { history } = await import('./history.svelte.js');
const { held } = await import('./held.svelte.js');

test('the last request that left is one of its project', () => {
	history.project = 'one';
	held.start();
	daemon.say({ left: { id: 'h1', exchange: 'e12' } } as unknown as HoldEvent);
	expect(held.last?.exchange).toBe('e12');
	history.project = 'two'; // which has another e12
	expect(held.last).toBeUndefined();
	daemon.say({ left: { id: 'h2', exchange: 'e13' } } as unknown as HoldEvent); // said late
	expect(held.last).toBeUndefined();
	history.project = 'one';
	expect(held.last?.exchange).toBe('e13');
});
