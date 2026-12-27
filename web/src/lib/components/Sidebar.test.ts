import { render } from 'svelte/server';
import { expect, test, vi } from 'vitest';

vi.mock('$app/state', () => ({ page: { url: new URL('http://127.0.0.1/') } }));

const { activity } = await import('#lib/activity.svelte.js');
const { history } = await import('#lib/history.svelte.js');
const { project } = await import('#lib/project.svelte.js');
const { default: Sidebar } = await import('./Sidebar.svelte');

const now = Date.parse('2026-01-01T00:01:00Z');
const shown = (narrow = false) => render(Sidebar, { props: { narrow, fold: () => {}, search: () => {}, now } }).body.replace(/<!--.*?-->/g, '');

test('the foot tells what is wrong before what goes well, folded too', () => {
	const said = () => [shown(), shown(true)].map((body) => /<div [^>]*title="([^"]*)" role="status">/.exec(body)?.[1]);
	const twice = (text: string) => [text, text];
	expect(said()).toEqual(twice('The proxy does not run'));
	project.proxy = '127.0.0.1:8080';
	expect(said()).toEqual(twice('The proxy listens on 127.0.0.1:8080'));
	history.recording = { failing: 'the disk is full' } as never;
	expect(said()).toEqual(twice('the disk is full'));
	project.trouble = 'silent';
	expect(said()[0]).toMatch(/^Voight does not answer/);
});

test('each agent says what it does, or how much it did', () => {
	activity.agents = [
		{ name: 'bob', calls: 3, last: '2026-01-01T00:00:00Z' },
		{ name: 'claude', calls: 1, last: '', running: [{ id: 'c1', actor: '', at: '2026-01-01T00:00:30Z', name: 'replay', about: 'e12' }] }
	];
	history.agents = ['agent:bob', 'agent:old']; // the last one sent before calls were kept
	const text = shown().replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ');
	expect(text).toContain('bob 1 min 3 calls claude 30 s replay e12 old no call kept');
});
