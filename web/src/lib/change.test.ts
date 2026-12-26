import { describe, expect, it } from 'vitest';
import { changes, summary } from './change.js';

const request = (line: string, headers = '', body = '') => `${line}\r\nHost: lab.test\r\n${headers}\r\n${body}`;
const said = (a: string, b: string) => summary(changes(a, b));

describe('what a replay changed', () => {
	const first = request('GET /orders/1041?view=full HTTP/1.1', 'Cookie: s=alice\r\n');
	it('says nothing of the same request', () => expect(changes(first, first)).toEqual([]));
	it('names the path and the query', () => {
		expect(said(first, first.replace('1041', '1040'))).toBe('path \u2192 1040');
		expect(said(first, first.replace('full', 'short'))).toBe('view \u2192 short');
	});
	it('does not show a secret', () => {
		expect(said(first, first.replace('alice', 'bob'))).toBe('cookie changed');
		expect(said(first, first.replace('Cookie: s=alice\r\n', ''))).toBe('cookie removed');
	});
	it('reads a JSON body, a form, and any other', () => {
		const json = (body: string) => request('POST / HTTP/1.1', `Content-Length: ${body.length}\r\n`, body);
		expect(changes(json('{"a":{"b":[1,2]}}'), json('{"a":{"b":[1,30]}}'))).toEqual([{ where: 'body a.b[1]', before: '2', after: '30' }]);
		const form = (body: string) => request('POST / HTTP/1.1', 'Content-Type: application/x-www-form-urlencoded\r\n', body);
		expect(said(form('a=1&b=2'), form('a=1&b=3'))).toBe('b \u2192 3');
		expect(said(json('one'), json('two'))).toBe('body changed');
		// The values are the same, and the bytes are not.
		expect(said(json('{"a":1}'), json('{"a": 1}'))).toBe('body changed');
	});
	it('compares the two versions of HTTP', () => {
		const listing = 'HTTP/2\n:method: GET\n:scheme: https\n:authority: lab.test\n:path: /orders/1041?view=full\ncookie: s=alice\n\n';
		expect(said(first, listing)).toBe('over HTTP/2');
	});
});
