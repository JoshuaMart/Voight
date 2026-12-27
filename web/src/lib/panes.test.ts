import { expect, it, vi } from 'vitest';
import { shownSizes, sizes } from './panes.js';

it('does not keep that the list was hidden', () => {
	const [open, hidden, alone] = [{ layout: [40, 60] }, { layout: [0, 100] }, { layout: [100] }];
	const kept = (now: object, before?: object) => JSON.parse(shownSizes(JSON.stringify(now), before ? JSON.stringify(before) : null));
	expect(kept({ two: open, one: alone })).toEqual({ two: open, one: alone });
	expect(kept({ two: hidden, one: alone }, { two: open })).toEqual({ two: open, one: alone });
	expect(kept({ two: hidden })).toEqual({});
	expect(kept({ two: open }, { two: hidden })).toEqual({ two: open });
});

it('keeps the sizes in the browser, whatever was there', () => {
	const stored = new Map([['list', 'of another version']]);
	vi.stubGlobal('localStorage', { getItem: (k: string) => stored.get(k) ?? null, setItem: (k: string, v: string) => stored.set(k, v) });
	try {
		sizes.setItem('list', '{"two":{"layout":[40,60]}}');
		sizes.setItem('list', '{"two":{"layout":[0,100]}}');
		expect(sizes.getItem('list')).toBe('{"two":{"layout":[40,60]}}');
	} finally {
		vi.unstubAllGlobals();
	}
});
