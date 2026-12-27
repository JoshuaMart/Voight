import { expect, test } from 'vitest';
import { countsOf, describe, lengthOf, sectionsOf } from './sequence.js';
import type { Connection, Sequence, Step } from './types.js';

const request = (stream: number, more: Partial<Step> = {}): Step => ({ kind: 'request', outcome: 'complete', size: 40, stream, hold: true, start_ms: stream, end_ms: stream + 1, ...more });
const exchange = (id: string, answered: number) => ({ id, actor: 'owner', at: '', scheme: 'https', host: 'x', port: 443, method: 'POST', path: '/', request_size: 1, response_size: 1, span: { sending_ms: 1, answered_ms: answered } });

test('steps say what they did', () => {
	expect(describe({ kind: 'send', size: 40, written: 40, writes: 2, split: [39], ms: 50, start_ms: 0 })).toEqual({ text: 'send 40 bytes in 2 writes, 50 ms apart', wrong: undefined });
	expect(describe({ kind: 'send', size: 40, written: 1, writes: 1, start_ms: 0, outcome: 'reset' }).wrong).toBe('1 byte left, the target reset the connection');
	expect(describe({ kind: 'read', responses: 2, got: 1, start_ms: 0, outcome: 'timeout' })).toEqual({ text: 'read 1 of 2 responses', wrong: 'its time was over' });
	expect(describe({ kind: 'read', responses: 1 }).text).toBe('read 1 response');
	expect(describe({ kind: 'send', size: 18, written: 0, outcome: 'skipped' })).toEqual({ text: 'send 18 bytes', wrong: undefined });
	expect(describe({ kind: 'send', size: 18 }).wrong).toBeUndefined();
	expect(describe({ kind: 'send', size: 18, start_ms: 0, error: 'broken pipe' }).wrong).toBe('nobody knows how much left, broken pipe');
	expect(describe({ kind: 'frames', frames: ['DATA'], size: 9, written: 0, start_ms: 0 })).toEqual({ text: 'frames DATA', wrong: '0 bytes of 9 left' });
	expect(describe(request(1, { unsent: 1 })).wrong).toBe('1 byte of the body did not leave');
	expect(describe({ kind: 'release', released: 4, bytes: 36, packets: 1, start_ms: 0 })).toEqual({ text: 'release 4 ends, 36 bytes in 1 packet', wrong: undefined });
	expect(describe({ kind: 'release', released: 90, bytes: 1800, packets: 2, early: 3, start_ms: 0 }).wrong).toMatch(/^they did not arrive together.*3 had their answer/);
});

test('requests that went the same way take one line, and exchanges follow', () => {
	const c: Connection = { id: 'a', open_ms: 2, ready_ms: 3, exchanges: ['e1', 'e2'], steps: [request(1), request(3), request(5), request(7, { outcome: 'reset' }), { kind: 'release', start_ms: 9, end_ms: 9 }] };
	const s = { outcome: 'complete', connections: [c], exchanges: [exchange('e1', 20), exchange('e2', 30)] } as unknown as Sequence;
	const [{ rows }, ...others] = sectionsOf(s);
	expect(others).toEqual([]);
	expect(rows.map((r) => (r.kind === 'step' ? r.text : r.key))).toEqual(['open', 'request \u00d7 3, from stream 1, end held', 'request on stream 7, end held', 'release 0 ends, 0 bytes', 'e1', 'e2']);
	expect(rows[0]).toMatchObject({ start: 1, end: 3 });
	expect(rows[1]).toMatchObject({ start: 1, end: 6 });
});

test('the answers of several connections are together', () => {
	const c = (id: string, exchanges: string[]): Connection => ({ id, exchanges, steps: [{ kind: 'sleep', ms: 1, outcome: 'complete', start_ms: 0, end_ms: 1 }] });
	const s = { outcome: 'complete', connections: [c('a', ['e2']), c('b', ['e1'])], exchanges: [exchange('e1', 20), exchange('e2', 30)] } as unknown as Sequence;
	const all = sectionsOf(s);
	expect(all.map((x) => x.connection?.id)).toEqual([undefined, 'a', 'b']);
	expect(all[0].rows.map((r) => r.kind === 'exchange' && [r.key, r.on])).toEqual([['e1', 'b'], ['e2', 'a']]);
	expect(all[1].rows.map((r) => r.key)).toEqual(['step 0']);
});

test('the axis goes to the last thing known', () => {
	const s = { outcome: 'complete', connections: [{ id: 'a', ready_ms: 3, steps: [request(1)] }], exchanges: [exchange('e1', 20)] } as unknown as Sequence;
	expect(lengthOf(s, 500)).toBe(20);
	expect(lengthOf({ ...s, outcome: 'running' }, 500)).toBe(500);
	expect(lengthOf({ ...s, connections: [], exchanges: [] }, 0)).toBe(0);
});

test('the most frequent answer comes first', () => expect(countsOf({ 0: 1, 200: 1, 409: 3 })).toBe('3 \u00d7 409, 1 \u00d7 no answer, 1 \u00d7 200'));
