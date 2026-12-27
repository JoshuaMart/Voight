import { beforeEach, expect, test, vi } from 'vitest';

interface Asked {
	name: string;
	request: object;
	answer: (m: unknown) => void;
}

// The daemon, which answers when the test says so.
const daemon = vi.hoisted(() => ({ waiting: [] as Asked[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	call: (name: string, request: object) => (name === 'proxy' ? Promise.resolve({}) : new Promise((answer) => daemon.waiting.push({ name, request, answer })))
}));

const { project } = await import('./project.svelte.js');
const { settings } = await import('./settings.svelte.js');

const turn = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
};

async function answer(m: object, at = 0) {
	const [{ request, answer }] = daemon.waiting.splice(at, 1);
	answer(m);
	await turn();
	return request;
}

const changes = (...ids: number[]) => ids.map((id) => ({ id }));

beforeEach(async () => {
	daemon.waiting.length = 0;
	project.name = 'one';
	settings.older = [];
	settings.refresh();
	await answer({ project: 'one', rate: 1, changes: changes(9, 8, 7), changes_left: 6 });
});

test('an answer that left before a change does not take it back', async () => {
	settings.refresh();
	const saved = settings.change({ rate: 5 }, 'one');
	expect(await answer({ project: 'one', rate: 5 }, 1)).toMatchObject({ rate: 5 });
	expect(await saved).toBe('');
	await answer({ project: 'one', rate: 1 });
	expect(settings.config?.rate).toBe(5);
});

test('what was typed for a project is not saved in another', async () => {
	project.name = 'two';
	for (const name of ['one', 'two']) expect(await settings.change({ rate: 5 }, name)).toMatch(/^Another project/); // the settings are still those of one
	expect(daemon.waiting).toEqual([]);
});

test('the older changes stay when new ones come, and go with the project', async () => {
	const all = () => [...settings.config!.changes!, ...settings.older].map((c) => c.id);
	settings.more();
	expect(await answer({ changes: changes(6, 5), changes_left: 4 })).toMatchObject({ before: 7 });
	settings.refresh();
	await answer({ project: 'one', changes: changes(11, 10, 9), changes_left: 8 });
	expect([all(), settings.left]).toEqual([[11, 10, 9, 8, 7, 6, 5], 4]);
	settings.refresh();
	await answer({ project: 'two', changes: changes(2, 1) });
	expect([all(), settings.left]).toEqual([[2, 1], 0]);
});

test('older changes asked for twice are listed once', async () => {
	settings.more();
	settings.more(); // a second click
	while (daemon.waiting.length > 0) await answer({ changes: changes(6, 5), changes_left: 4 });
	expect(settings.older.map((c) => c.id)).toEqual([6, 5]);
	settings.more();
	expect(await answer({ changes: changes(4) })).toMatchObject({ before: 5 });
	expect(settings.older.map((c) => c.id)).toEqual([6, 5, 4]);
});

test('older changes that come late follow what is shown then', async () => {
	settings.more();
	settings.refresh();
	await answer({ project: 'one', changes: changes(10, 9, 8), changes_left: 7 }, 1); // 7 left the first page
	await answer({ changes: changes(6, 5), changes_left: 4 });
	expect(await answer({ changes: changes(7, 6), changes_left: 5 })).toMatchObject({ before: 8 });
	expect([settings.older.map((c) => c.id), settings.left]).toEqual([[7, 6], 5]);

	settings.more();
	settings.refresh();
	await answer({ project: 'two', changes: changes(8, 7, 6), changes_left: 5 }, 1);
	await answer({ changes: changes(5) });
	expect([daemon.waiting, settings.older, settings.left]).toEqual([[], [], 5]);
});
