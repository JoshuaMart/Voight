import { afterEach, beforeEach, expect, test, vi } from 'vitest';

vi.mock('$app/navigation', () => ({ goto: () => {} }));

const { keyed } = await import('./actions.js');

let open = false; // a dialog or a menu

beforeEach(() => {
	open = false;
	vi.stubGlobal('document', { querySelector: () => (open ? {} : null) });
});
afterEach(() => void vi.unstubAllGlobals());

/** Presses a key where the focus is on an element inside of others, and reports what it did. */
function press(key: string, tagName = 'BODY', inside: string[] = [], more: Partial<KeyboardEvent> = {}) {
	const done: string[] = [];
	const target = { tagName, blur: () => done.push('blur'), closest: (selectors: string) => inside.find((s) => selectors.includes(s)) ?? null };
	const event = { key, target, preventDefault: () => done.push('taken'), ...more } as unknown as KeyboardEvent;
	keyed(event, { r: () => done.push('repeat'), ' ': () => done.push('resize'), Escape: () => done.push('close') });
	return done.join(' ');
}

test('a key acts on the list, and not on what else has the focus', () => {
	expect([press('r'), press(' '), press('x')]).toEqual(['taken repeat', 'taken resize', '']);
	expect([press('r', 'INPUT'), press('r', 'TEXTAREA'), press('Escape', 'INPUT')]).toEqual(['', '', 'blur']);
	expect([press(' ', 'BUTTON', ['button:not([data-row])']), press('r', 'BUTTON', ['button:not([data-row])'])]).toEqual(['', 'taken repeat']);
	expect(press('r', 'BUTTON', ['[role=tablist]'])).toBe('');
	open = true;
	expect(press('Escape')).toBe('');
});

test('the keys of the browser stay its own', () => {
	for (const more of [{ metaKey: true }, { ctrlKey: true }, { altKey: true }, { defaultPrevented: true }]) expect(press('r', 'BODY', [], more)).toBe('');
});
