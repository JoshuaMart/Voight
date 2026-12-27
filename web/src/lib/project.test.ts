import { beforeEach, expect, test, vi } from 'vitest';

interface Stream {
	signal: AbortSignal;
	end: () => void;
	fail: (e: Error) => void;
}

const daemon = vi.hoisted(() => ({ changed: (_: string) => {}, streams: [] as Stream[], configured: [] as ((c: unknown) => void)[], listens: [] as ((p: unknown) => void)[] }));
vi.mock('./api.js', () => ({
	CallError: class extends Error {},
	isRefused: (e: Error) => e.message === 'refused',
	watch: (changed: (project: string) => void, signal: AbortSignal) =>
		new Promise<void>((end, fail) => {
			daemon.changed = changed;
			daemon.streams.push({ signal, end, fail });
			signal.addEventListener('abort', () => fail(new Error('aborted')));
		}),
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
	daemon.streams = [];
	const { project } = await import('./project.svelte.js');
	project.follow(new AbortController().signal);
	await turn();
	return project;
}

beforeEach(() => {
	vi.stubGlobal('document', Object.assign(new EventTarget(), { hidden: false }));
	return () => (vi.unstubAllGlobals(), vi.useRealTimers());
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

test('a hidden page gives its stream back, and takes one again once it is seen', async () => {
	const project = await opened();
	const look = (hidden: boolean) => {
		Object.assign(document, { hidden });
		document.dispatchEvent(new Event('visibilitychange'));
		return turn();
	};
	daemon.changed('one');
	await look(true);
	expect([daemon.streams.length, daemon.streams[0].signal.aborted]).toEqual([1, true]);
	await look(false);
	expect([daemon.streams.length, daemon.streams[1].signal.aborted, project.trouble]).toEqual([2, false, '']);
});

test('a daemon that stopped is asked for again, less and less often, until it is back', async () => {
	vi.useFakeTimers();
	const project = await opened();
	const forget = vi.fn();
	project.onOpen(forget);
	daemon.changed('one');
	daemon.streams[0].end();
	await turn();
	expect(project.trouble).toBe('silent');
	await vi.advanceTimersByTimeAsync(500);
	expect(daemon.streams.length).toBe(2);
	daemon.streams[1].fail(new TypeError('no connection'));
	await vi.advanceTimersByTimeAsync(999);
	expect(daemon.streams.length).toBe(2);
	await vi.advanceTimersByTimeAsync(1);
	expect(daemon.streams.length).toBe(3);

	daemon.changed('one');
	expect(project.trouble).toBe('');
	expect(daemon.listens.length).toBe(2); // the proxy may have another address
	expect(forget).toHaveBeenCalledTimes(1); // the project is the same
});

test('a token that is refused is not sent again', async () => {
	vi.useFakeTimers();
	const project = await opened();
	daemon.streams[0].fail(new Error('refused'));
	await vi.advanceTimersByTimeAsync(60_000);
	expect([project.trouble, daemon.streams.length]).toEqual(['refused', 1]);
});
