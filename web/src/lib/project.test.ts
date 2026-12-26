import { beforeEach, expect, test, vi } from 'vitest';

const daemon = vi.hoisted(() => ({ changed: (_: string) => {}, configured: [] as ((c: unknown) => void)[], listens: [] as ((p: unknown) => void)[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	isRefused: () => false,
	watch: (changed: (project: string) => void) => ((daemon.changed = changed), new Promise(() => {})),
	call: (name: string) => new Promise((answer) => (name === 'configure' && daemon.configured.push(answer), name === 'proxy' && daemon.listens.push(answer)))
}));

const turn = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
};

/** A page that just opened. */
async function opened() {
	vi.resetModules();
	daemon.configured = [];
	daemon.listens = [];
	const { project } = await import('./project.svelte.js');
	project.follow(new AbortController().signal);
	await turn();
	return project;
}

beforeEach(() => {
	vi.stubGlobal('document', { hidden: false, addEventListener: () => {}, removeEventListener: () => {} });
	return () => vi.unstubAllGlobals();
});

// Those that say themselves which project they are about, and compare it with the open one.
const named = ['held', 'settings'];

test('each store says what it forgets of another project', () => {
	const sources = import.meta.glob<string>('./*.svelte.ts', { query: '?raw', import: 'default', eager: true });
	const stores = Object.entries(sources).filter(([, text]) => /^export const \w+ = new /m.test(text)).map(([path]) => path.slice(2, -'.svelte.ts'.length));
	expect(stores).toEqual(expect.arrayContaining(['project', 'history', ...named]));
	const silent = stores.filter((name) => name !== 'project' && !sources[`./${name}.svelte.ts`].includes(named.includes(name) ? 'project.name' : 'project.onOpen('));
	expect(silent).toEqual([]);
});

test('a project that opens is told once, and to a store that comes later', async () => {
	const project = await opened();
	const early: string[] = [];
	const late: string[] = [];
	project.onOpen((name) => early.push(name));
	expect(early).toEqual([]);
	daemon.changed('one');
	daemon.changed('one');
	project.onOpen((name) => late.push(name));
	daemon.changed('two');
	expect([early, late]).toEqual([['one', 'two'], ['one', 'two']]);
	expect(project.version).toBe(3);
});

test('a page leaves what it shows only when another project takes its place', async () => {
	const project = await opened();
	const left = vi.fn();
	const stop = project.onLeave(left);
	daemon.changed('one');
	daemon.changed('one');
	expect(left).not.toHaveBeenCalled();
	daemon.changed('two');
	expect(left).toHaveBeenCalledTimes(1);
	stop();
	daemon.changed('three');
	expect(left).toHaveBeenCalledTimes(1);
});

test('the scope and the accounts are those of the project that is open', async () => {
	const project = await opened();
	daemon.changed('one');
	daemon.changed('two');
	daemon.configured.shift()!({ allowed: ['one.test'], identities: [{ name: 'bob' }] });
	await turn();
	daemon.configured.shift()!({ allowed: ['two.test', 'b.test'] });
	await turn();
	expect([project.scope, project.identities]).toEqual(['two.test, b.test', []]);
	expect(daemon.configured.length).toBe(0);
});

test('the address of the proxy is asked once for a stream', async () => {
	const project = await opened();
	daemon.changed('one');
	daemon.changed('two');
	expect(daemon.listens.length).toBe(1);
	daemon.listens[0]({ address: '127.0.0.1:8080' });
	await turn();
	expect(project.proxy).toBe('127.0.0.1:8080');
});
