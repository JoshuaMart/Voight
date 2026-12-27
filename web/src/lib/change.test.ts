import { describe, expect, it } from 'vitest';
import { changes, summary } from './change.js';

const request = (line: string, headers = '', body = '') => `${line}\r\nHost: lab.test\r\n${headers}\r\n${body}`;
const said = (a: string, b: string) => summary(changes(a, b));

describe('what a replay changed', () => {
	const first = request('GET /orders/1041?view=full HTTP/1.1', 'Cookie: s=alice\r\n');
	it('says nothing of the same request', () => expect(changes(first, first)).toEqual([]));
	it('names the method, and a header given twice', () => {
		expect(said(first, first.replace('GET', 'PUT'))).toBe('method \u2192 PUT');
		expect(said(first, first.replace('Host: lab.test', 'Host: other.test\r\nHost: lab.test'))).toBe('host \u2192 other.test, lab.test');
	});
	it('names the path and the query', () => {
		expect(said(first, first.replace('1041', '1040'))).toBe('path \u2192 1040');
		expect(said(first, first.replace('full', 'short'))).toBe('view \u2192 short');
	});
	it('does not show a secret', () => {
		expect(said(first, first.replace('alice', 'bob'))).toBe('cookie changed');
		expect(said(first, first.replace('Cookie: s=alice\r\n', ''))).toBe('cookie removed');
		expect(said(first, first.replace('Cookie: s=alice', 'Cookie: s=alice\r\nAuthorization: Bearer x'))).toBe('authorization changed');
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
	it('keeps each of the parameters given twice', () => {
		const query = (text: string) => request(`GET /item${text} HTTP/1.1`);
		expect(said(query('?id=1&id=2'), query('?id=9&id=2'))).toBe('id \u2192 9');
		expect(said(query('?id=1'), query('?id=1&id=2'))).toBe('id (2) \u2192 2');
		// The same value, written in another way.
		expect(changes(query('?f=../a'), query('?f=%2e%2e/a'))).toEqual([{ where: 'query f', before: 'f=../a', after: 'f=%2e%2e/a' }]);
		expect(said(query('?a=1&b=2'), query('?b=2&a=1'))).toBe('path \u2192 item?b=2&a=1');
		expect(said(query(''), query('?'))).toBe('path \u2192 item?');
	});
	it('reads the values of a JSON body as they are written', () => {
		const json = (body: string) => request('POST / HTTP/1.1', '', body);
		expect(said(json('{"id":12345678901234567890,"n":1}'), json('{"id":12345678901234567891,"n":2}'))).toBe('id \u2192 12345678901234567891, n \u2192 2');
		expect(said(json('{"role":"admin","n":1}'), json('{"role":"user","role":"admin","n":1}'))).toBe('role \u2192 user, role (2) \u2192 admin');
		expect(said(json('{"id":null,"n":1}'), json('{"id":"null","n":1}'))).toBe('id \u2192 "null"');
		expect(said(json('{"a":{},"b":"x, {y}"}'), json('{"a":[],"b":"x"}'))).toBe('a \u2192 [], b \u2192 x');
		expect(said(json('[{"a":1}]'), json('[{"a":1},{"a":2}]'))).toBe('[1].a \u2192 2');
	});
	it('tells of a length only when it does not follow the body', () => {
		const post = (headers: string, body: string) => request('POST / HTTP/1.1', headers, body);
		expect(said(post('Content-Length: 3\r\n', 'one'), post('Content-Length: 5\r\n', 'three'))).toBe('body changed');
		expect(said(post('Content-Length: 3\r\n', 'one'), post('Content-Length: 0\r\n', 'one'))).toBe('content-length \u2192 0');
		expect(said(post('Content-Length: 3\r\n', 'one'), post('Content-Length: 4\r\n', 'three'))).toBe('content-length \u2192 4, body changed');
		expect(said(post('Transfer-Encoding: chunked\r\n', 'x'), post('Transfer-Encoding: xchunked\r\n', 'x'))).toBe('transfer-encoding \u2192 xchunked');
	});
	it('compares the two versions of HTTP', () => {
		const listing = 'HTTP/2\n:method: GET\n:scheme: https\n:authority: lab.test\n:path: /orders/1041?view=full\ncookie: s=alice\n\n';
		expect(said(first, listing)).toBe('over HTTP/2');
	});
});

describe('a large body', () => {
	const request = (body: string) => 'POST / HTTP/1.1\r\n\r\n' + body;
	it('has as many changes as it needs', () => {
		const numbers = (n: number) => request(JSON.stringify(Array.from({ length: 200_000 }, (_, i) => i + n)));
		expect(changes(numbers(0), numbers(1)).length).toBe(200_000);
	});
	it('may have a long text', () => {
		const text = (end: string) => request(JSON.stringify({ a: 'x"\\'.repeat(3_000_000) + end }));
		expect(changes(text('1'), text('2')).map((c) => c.where)).toEqual(['body a']);
	});
	it('may be deep', () => {
		const deep = (value: string) => request('['.repeat(20_000) + value + ']'.repeat(20_000));
		expect(changes(deep('1'), deep('2'))).toEqual([{ where: 'body ' + '[0]'.repeat(20_000), before: '1', after: '2' }]);
	});
});
