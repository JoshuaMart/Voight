import { expect, test } from 'vitest';
import { size, span, status } from './format.js';
import type { Exchange } from './types.js';

test('a status is that of the answer, or why there is none', () => {
	const of = (e: Partial<Exchange>) => status(e as Exchange);
	expect(of({ status: 200, outcome: 'complete' })).toEqual({ text: '200', tone: 'ok', why: undefined });
	expect(of({ status: 200, outcome: 'timeout' }).why).toBe('ended by: timeout');
	expect(of({ outcome: 'timeout', gave_up_ms: 10001.2 }).why).toBe('ended by: timeout, 10001 ms after the request');
	expect(of({ status: 200, outcome: 'closed', reset: 'CANCEL' }).why).toBe('stream reset: CANCEL');
	expect(of({ outcome: 'client-closed' })).toEqual({ text: 'no answer', tone: 'wait', why: 'given up by the browser' });
	expect(of({ open: true }).text).toBe('open');
	expect(of({ not_sent: 'out of scope', open: true })).toEqual({ text: 'not sent', tone: 'fail', why: 'out of scope' });
});

test('a status has the colour of what it means', () => {
	const tone = (code: number) => status({ status: code } as Exchange).tone;
	expect([101, 200, 204].map(tone)).toEqual(['ok', 'ok', 'ok']);
	expect([301, 304].map(tone)).toEqual(['moved', 'moved']);
	expect([400, 404, 429].map(tone)).toEqual(['wait', 'wait', 'wait']);
	expect([401, 403, 500, 503].map(tone)).toEqual(['fail', 'fail', 'fail', 'fail']);
});

test('sizes and times change their unit', () => {
	expect([999, 1000, 99_900, 100_000, 1_000_000].map(size)).toEqual(['999 B', '1.0 kB', '99.9 kB', '100 kB', '1.0 MB']);
	expect([-5, 59_999, 60_000, 3_600_000, 86_400_000].map(span)).toEqual(['0 s', '59 s', '1 min', '1 h', '1 d']);
});
