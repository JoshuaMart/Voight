// @vitest-environment effects

import { beforeEach, expect, test, vi } from 'vitest';

const daemon = vi.hoisted(() => ({ changed: (_: string) => {} }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	isRefused: () => false,
	watch: (changed: (project: string) => void) => ((daemon.changed = changed), new Promise(() => {})),
	call: () => new Promise(() => {})
}));

const { history } = await import('./history.svelte.js');
const { project } = await import('./project.svelte.js');
const { Split } = await import('./split.svelte.js');

const turn = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
};

/** A page with its list, which is there or hidden. */
async function page(open: () => boolean) {
	const list = { shown: true, collapse: () => void (list.shown = false), expand: () => void (list.shown = true) };
	let split!: InstanceType<typeof Split>;
	const leave = $effect.root(() => {
		split = new Split(open);
	});
	split.pane = list;
	await turn();
	return { list, split, leave };
}

beforeEach(async () => {
	vi.stubGlobal('document', { hidden: false, addEventListener: () => {}, removeEventListener: () => {} });
	history.selected = '';
	return () => vi.unstubAllGlobals();
});

test('what closes gives the list back, and the next one opens under it', async () => {
	let id = $state('e1');
	const { list, split, leave } = await page(() => !!id);
	split.resize();
	await turn();
	expect([list.shown, split.wide]).toEqual([false, true]);
	id = 'e2'; // from one to the other, the list stays hidden
	await turn();
	expect([list.shown, split.wide]).toEqual([false, true]);
	id = '';
	await turn();
	expect([list.shown, split.wide]).toEqual([true, false]);
	id = 'e3';
	await turn();
	expect([list.shown, split.wide]).toEqual([true, false]);
	split.resize();
	await turn();
	expect(list.shown).toBe(false);
	split.resize();
	await turn();
	expect(list.shown).toBe(true);
	leave();
});

test('an exchange of another project does not stay enlarged', async () => {
	project.follow(new AbortController().signal);
	await turn();
	daemon.changed('one');
	const { list, split, leave } = await page(() => !!history.selected);
	history.selected = 'e1';
	split.resize();
	daemon.changed('one');
	await turn();
	expect([list.shown, split.wide]).toEqual([false, true]);
	daemon.changed('two');
	await turn();
	expect(history.selected).toBe('');
	expect([list.shown, split.wide]).toEqual([true, false]);
	history.selected = 'e2';
	await turn();
	expect([list.shown, split.wide]).toEqual([true, false]);
	leave();
});

test('after a drag, the next resize does the opposite of what is seen', async () => {
	const { list, split, leave } = await page(() => true);
	list.shown = false; // dragged shut
	split.hidden();
	await turn();
	expect([list.shown, split.wide]).toEqual([false, true]);
	split.resize();
	await turn();
	expect([list.shown, split.wide]).toEqual([true, false]);
	split.resize();
	await turn();
	list.shown = true; // dragged open
	split.shown();
	await turn();
	expect([list.shown, split.wide]).toEqual([true, false]);
	split.resize();
	await turn();
	expect([list.shown, split.wide]).toEqual([false, true]);
	leave();
});
