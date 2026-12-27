// @vitest-environment effects

import { afterEach, beforeEach, expect, test, vi } from 'vitest';

interface Asked {
	name: string;
	request: object;
	answer: (m: unknown) => void;
	refuse: (e: Error) => void;
	signal?: AbortSignal;
}

// The daemon, which answers when the test says so, and what the page then does.
const daemon = vi.hoisted(() => ({ waiting: [] as Asked[] }));
const did = vi.hoisted(() => [] as string[]);
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	call: (name: string, request: object, signal?: AbortSignal) => new Promise((answer, refuse) => daemon.waiting.push({ name, request, answer, refuse, signal }))
}));
vi.mock('$app/navigation', () => ({ goto: (path: string) => did.push('go to ' + path) }));
vi.mock('./repeater.svelte.js', () => ({ repeater: { open: (e: { id: string }) => did.push('repeat ' + e.id), blank: () => did.push('blank') } }));
vi.mock('./history.svelte.js', () => ({ none: { status: '', host: '' }, history: { set: (f: object) => did.push('history ' + JSON.stringify(f)) } }));
vi.mock('./sitemap.svelte.js', () => ({ sitemap: { set: (f: object) => did.push('sitemap ' + JSON.stringify(f)) } }));
vi.mock('./held.svelte.js', () => ({ held: { on: false, start: () => did.push('hold'), stop: () => did.push('stop') } }));
vi.mock('./activity.svelte.js', () => ({ activity: { agents: [{ name: 'bob' }] } }));

const { held } = await import('./held.svelte.js');
const { Palette } = await import('./palette.svelte.js');

let open = $state(false);
let palette: InstanceType<typeof Palette>;
let leave = () => {};

beforeEach(async () => {
	vi.useFakeTimers();
	open = false;
	leave = $effect.root(() => {
		palette = new Palette(() => open, () => ((open = false), did.push('close')), (id) => did.push('show ' + id));
	});
	open = true;
	await wait(200);
	await answer('projects', [{ name: 'here', open: true }, { name: 'other' }]);
	did.length = 0;
});

afterEach(() => {
	leave();
	vi.useRealTimers();
	daemon.waiting.length = 0;
	Object.assign(held, { on: false });
});

const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

async function answer(name: string, m: unknown) {
	const asked = daemon.waiting.shift()!;
	expect(asked?.name).toBe(name);
	if (m instanceof Error) asked.refuse(m);
	else asked.answer(m);
	await wait(0);
	return asked.request;
}

async function type(text: string) {
	palette.text = text;
	await wait(200);
}

const names = () => palette.groups.flatMap((g) => g.items.map((i) => i.name));

async function choose(name: string) {
	palette.choose(palette.groups.flatMap((g) => g.items).find((i) => i.name === name)!);
	await wait(0);
	return did.splice(0);
}

test('all that can be done is there before anything is typed', () => {
	expect(palette.groups.map((g) => [g.heading, ...g.items.map((i) => i.name)].join(' | '))).toEqual([
		'Repeater | New request',
		'History | Show what called back | Show what was not sent | Show all',
		'Sitemap | Show the routes never replayed | Show the parameters never tried',
		'Held | Hold the requests of the browser',
		'Agents | Show what bob does',
		'Project | Settings',
		'Projects | Open the project other' // and not the one that is open
	]);
	expect(daemon.waiting).toEqual([]);
});

test('an action closes the search, does its part, and shows its page', async () => {
	expect(await choose('New request')).toEqual(['close', 'blank', 'go to /repeater']);
	expect(await choose('Show what called back')).toEqual(['close', 'history {"status":"callback"}', 'go to /']);
	expect(await choose('Show what was not sent')).toEqual(['close', 'history {"status":"not-sent"}', 'go to /']);
	expect(await choose('Show all')).toEqual(['close', 'history {"status":"","host":""}', 'go to /']);
	expect(await choose('Show the routes never replayed')).toEqual(['close', 'sitemap {"left":"route"}', 'go to /sitemap']);
	expect(await choose('Show the parameters never tried')).toEqual(['close', 'sitemap {"left":"parameter"}', 'go to /sitemap']);
	expect(await choose('Hold the requests of the browser')).toEqual(['close', 'hold', 'go to /held']);
	expect(await choose('Show what bob does')).toEqual(['close', 'go to /agent/bob']);
	expect(await choose('Settings')).toEqual(['close', 'go to /settings']);
});

test('what is held can be stopped from here', async () => {
	Object.assign(held, { on: true });
	await type('HOLD');
	expect(names()).toEqual(['Stop holding requests']);
	expect(await choose('Stop holding requests')).toEqual(['close', 'stop', 'go to /held']);
});

test('a text finds actions by their names, and exchanges by the daemon, once it is typed', async () => {
	palette.text = ' sho';
	await wait(199);
	palette.text = ' Show ALL ';
	await wait(199);
	expect(daemon.waiting).toEqual([]);
	expect(names()).toEqual(['Show all']);
	await wait(1);
	expect(await answer('search', { exchanges: [{ id: 'e7' }, { id: 'e3' }] })).toEqual({ text: 'Show ALL', limit: 12 });
	expect(names()).toEqual(['e7', 'e3', 'Show all']);
	expect(await choose('e3')).toEqual(['close', 'show e3']);
	await type('nothing like it');
	await answer('search', new Error('refused'));
	expect(names()).toEqual([]);
});

test('an answer about a text that changed since is dropped', async () => {
	await type('one');
	const late = daemon.waiting.shift()!;
	await type('two');
	expect(late.signal?.aborted).toBe(true);
	await answer('search', { exchanges: [{ id: 'e2' }] });
	late.answer({ exchanges: [{ id: 'e1' }] });
	await wait(0);
	expect(names()).toEqual(['e2']);
});

test('an identifier opens the exchange or the sequence that has it', async () => {
	await type('e1');
	expect(await answer('read', { exchange: { id: 'e1' } })).toEqual({ id: 'e1', view: 'head' });
	expect(names()).toEqual(['e1', 'Open e1 in Repeater']);
	expect(await choose('Open e1 in Repeater')).toEqual(['close', 'repeat e1', 'go to /repeater']);
	await type('s4');
	await answer('search', { exchanges: [] });
	expect(await choose('Open the sequence s4')).toEqual(['close', 'go to /sequences/s4']);
});

test('Enter never opens the exchange of an identifier that is not all typed', async () => {
	await type('e1');
	await answer('read', { exchange: { id: 'e1' } });
	palette.text = 'e12'; // whose answer is not there yet
	expect(names()).toEqual([]);
	await wait(200);
	await answer('read', new Error('no such exchange'));
	expect(names()).toEqual([]);
});

test('another project opens, or says why it cannot', async () => {
	palette.choose(palette.groups.at(-1)!.items[0]);
	expect(await answer('projects/open', new Error('the disk is full'))).toEqual({ name: 'other' });
	expect([palette.error, did]).toEqual(['the disk is full', []]); // the search stays
	palette.choose(palette.groups.at(-1)!.items[0]);
	await answer('projects/open', {});
	expect(did).toEqual(['close']);
});

test('the search starts from nothing each time', async () => {
	await type('one');
	await answer('search', { exchanges: [{ id: 'e1' }] });
	palette.error = 'the disk is full';
	open = false;
	await wait(0);
	open = true;
	await wait(0);
	expect([palette.text, palette.error, names().includes('e1')]).toEqual(['', '', false]);
	await answer('projects', [{ name: 'new' }]);
	expect(names()).toContain('Open the project new');
});
