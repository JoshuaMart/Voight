import { expect, it } from 'vitest';
import { shownSizes } from './panes.js';

it('does not keep that the list was hidden', () => {
	const [open, hidden, alone] = [{ layout: [40, 60] }, { layout: [0, 100] }, { layout: [100] }];
	const kept = (now: object, before?: object) => JSON.parse(shownSizes(JSON.stringify(now), before ? JSON.stringify(before) : null));
	expect(kept({ two: open, one: alone })).toEqual({ two: open, one: alone });
	expect(kept({ two: hidden, one: alone }, { two: open })).toEqual({ two: open, one: alone });
	expect(kept({ two: hidden })).toEqual({});
	expect(kept({ two: open }, { two: hidden })).toEqual({ two: open });
});
