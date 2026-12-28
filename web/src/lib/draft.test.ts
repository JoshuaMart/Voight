import { describe, expect, it } from 'vitest';
import { fromLineEnds, lineEnds } from './content.js';
import { changed, hostOf, loose, pathEdits, places, valueFor, wrongLength } from './draft.js';
import type { Draft } from './types.js';

describe('line ends', () => {
	it('come back as they were, in any order', () => {
		const pieces = ['a', '\r', '\n', '\r\n'];
		for (let n = 0; n < 4 ** 5; n++) {
			const text = [0, 1, 2, 3, 4].map((i) => pieces[Math.floor(n / 4 ** i) % 4]).join('');
			for (const listing of [false, true]) expect(fromLineEnds(lineEnds(text, listing), listing)).toBe(text);
		}
	});
	it('are those of HTTP/1.1 when they are typed', () => {
		expect(fromLineEnds('a\nb\u240a\nc\u240dd')).toBe('a\r\nb\nc\rd');
		expect(fromLineEnds('a\nb', true)).toBe('a\nb');
	});
});

const draft = (...fields: [string, string, string][]): Draft => ({
	request: {}, protocol: 'h2', method: 'GET', path: '/', fields: fields.map(([part, name, text]) => ({ part, name, value: { text } }))
});

it('ranks the fields of a name, and skips those of the first line', () => {
	const now = places(draft(['path', '', '/'], ['query', 'id', '1'], ['query', 'id', '2'], ['header', ':path', '/'], ['header', ':authority', 'a'], ['header', 'X-A', '1'], ['header', 'x-a', '2']));
	expect(now.map((p) => p.key)).toEqual(['query id 0', 'query id 1', 'header host 0', 'header x-a 0', 'header x-a 1']);
	expect(changed(now, places(draft(['query', 'id', '1'], ['query', 'id', '3'], ['header', 'Host', 'a'], ['header', 'X-A', '1'])))).toEqual(new Set(['query id 1', 'header x-a 1']));
});

it('has no text for bytes that are not text, and still tells that they changed', () => {
	const of = (base64: string) => places({ ...draft(), fields: [{ part: 'body', value: { base64 } }] });
	expect(of('/w==')).toMatchObject([{ key: 'body  0', text: undefined }]);
	expect([changed(of('/w=='), of('/w==')).size, changed(of('/g=='), of('/w==')).size]).toEqual([0, 1]);
});

describe('what is typed', () => {
	it('goes as it is, but for what would end it', () => {
		expect(valueFor('query', "'%00<\u00e9 &#+")).toEqual({ value: "'%00<%C3%A9%20%26%23+", raw: true });
		expect(valueFor('form', 'a&b', true)).toEqual({ value: 'a&b' });
		expect(valueFor('header', 'a\nb')).toEqual({ value: 'a\nb', raw: true });
		expect(loose('/a b?c')).toBe('/a%20b?c');
	});
	it('is no name because it has braces', () => {
		expect(valueFor('query', '{{7*7}}')).toEqual({ value: '{{7*7}}', raw: true });
		expect(valueFor('form', "{{'a'.b}}")).toEqual({ value: "{{'a'.b}}", raw: true });
		expect(valueFor('json', '"{{7*7}}"')).toEqual({ value: '"{{7*7}}"', raw: true });
	});
	it('is JSON when it can be', () => {
		expect(valueFor('json', '12345678901234567890')).toEqual({ value: '12345678901234567890', raw: true });
		expect(valueFor('json', '"2"')).toEqual({ value: '"2"', raw: true });
		expect(valueFor('json', 'admin')).toEqual({ value: 'admin' });
	});
	it('leaves the encoding of a secret to the daemon', () => {
		expect(valueFor('query', '{{bob.cookie}}')).toEqual({ value: '{{bob.cookie}}' });
		expect(valueFor('json', '"{{bob.token.csrf}}"')).toEqual({ value: '{{bob.token.csrf}}' });
		expect(valueFor('json', '"{{e5.field.csrf}}"')).toEqual({ value: '{{e5.field.csrf}}' });
	});
});

it('splits the edits of a path', () => {
	expect(pathEdits('/a?x=1', '/b?x=1')).toEqual([{ op: 'set', part: 'path', value: '/b', raw: true }]);
	expect(pathEdits('/a?x=1', '/a')).toEqual([{ op: 'remove', part: 'query' }]);
	expect(pathEdits('/a', '/a?')).toEqual([{ op: 'set', part: 'query', value: '', raw: true }]);
	expect(pathEdits('/a', '/a')).toEqual([]);
	expect(pathEdits('/a%20b?c=%C3%A9', '/a b?c=\u00e9')).toEqual([]);
});

it('counts the bytes after the head', () => {
	expect(wrongLength('POST / HTTP/1.1\r\nContent-Length: 2\r\n\r\n\u00e9')).toBeUndefined();
	expect(wrongLength('POST / HTTP/1.1\r\ncontent-length: 1\r\n\r\n\u00e9')).toEqual({ said: '1', real: 2 });
	expect(wrongLength('POST / HTTP/1.1\r\nA: b\r\n\r\nabc')).toEqual({ said: undefined, real: 3 });
	expect(wrongLength('GET / HTTP/1.1\r\nA: b\r\n\r\n')).toBeUndefined();
	expect(wrongLength('POST / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 9\r\n\r\nabc')).toBeUndefined(); // on purpose
	expect(wrongLength('POST / HTTP/1.1\r\nContent-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\nabc')).toBeUndefined();
});

it('reads the host of a target that has a path', () => expect(hostOf('https://a.test:8443/b:1')).toBe('a.test'));

it('sends the line ends of a value, and not the characters that show them', () => {
	// A field shows its value with lineEnds, and gives back what was typed in it.
	const typed = lineEnds('1\r\n', true).replace('1', '2');
	expect(valueFor('form', typed)).toEqual({ value: '2%0D%0A', raw: true });
	expect(valueFor('query', '{{bob.token.csrf}}\u240d')).toEqual({ value: '{{bob.token.csrf}}\r' });
	expect(valueFor('json', '{\u240d\n"a": 1}')).toEqual({ value: '{\r\n"a": 1}', raw: true });
});
