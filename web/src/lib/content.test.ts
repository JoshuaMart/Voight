import { describe, expect, it, test } from 'vitest';
import { decode, headPieces, jsonPieces, lineEnds, mark, textOf } from './content.js';

const bytes = (...all: number[]) => new Uint8Array(all);
const text = (pieces: { text: string }[] | undefined) => pieces?.map((p) => p.text).join('');

describe('bytes', () => {
	it('keeps what is UTF-8, and shows the rest', () => {
		expect(decode(new TextEncoder().encode('café \u{1f600}'))).toBe('café \u{1f600}');
		expect(decode(bytes(0x61, 0xe9, 0x00))).toBe('a\\xe9\u0000');
		expect(decode(bytes(0xef, 0xbb, 0xbf, 0x61))).toBe('\ufeffa'); // a mark that no text shows
		expect(textOf({ base64: btoa('a\xe9') })).toBe('a\\xe9');
		expect(textOf(undefined)).toBe('');
	});
	it('shows a line end alone', () => {
		expect(lineEnds('a\r\nb\nc\rd')).toBe('a\nb\u240a\nc\u240dd');
	});
});

describe('JSON', () => {
	it('indents without touching the values', () => {
		const document = '{"id":12345678901234567890,"id":1.0,"a":[],"b":{},"c":[1,{"d":"x: {,}\\""}]}';
		expect(text(jsonPieces(document))).toBe(
			'{\n  "id": 12345678901234567890,\n  "id": 1.0,\n  "a": [],\n  "b": {},\n  "c": [\n    1,\n    {\n      "d": "x: {,}\\""\n    }\n  ]\n}'
		);
	});
	it('sets the names back, and not a value that looks like one', () => {
		expect(jsonPieces('{"a":"a"}')).toEqual([{ text: '{\n  ' }, { text: '"a"', kind: 'dim' }, { text: ': ' }, { text: '"a"', kind: 'value' }, { text: '\n}' }]);
	});
	it('leaves what is not a document', () => {
		for (const other of ['{"a":', '<p>', '12', '']) expect(jsonPieces(other)).toBeUndefined();
	});
});

it('splits a head', () => {
	expect(headPieces('GET / HTTP/1.1\r\nA: b\r\nodd\r\n\r\n')).toEqual([
		{ text: 'GET / HTTP/1.1\n', kind: 'strong' },
		{ text: 'A:', kind: 'dim' },
		{ text: ' b\n' },
		{ text: 'odd' }
	]);
	expect(headPieces('HTTP/2\n:path: /a')[1]).toEqual({ text: ':path:', kind: 'dim' });
});

it('marks a text wherever it is, whatever its characters', () => {
	expect(mark([{ text: 'a(.*)b' }], ['(.*)'])).toEqual([{ text: 'a' }, { text: '(.*)', kind: 'mark' }, { text: 'b' }]);
	expect(mark([{ text: 'a' }], ['', 'a'])).toEqual([{ text: 'a' }]);
});

test('no component makes HTML of a text, which a target may have written', () => {
	const sources = Object.entries(import.meta.glob<string>('../**/*.svelte', { query: '?raw', import: 'default', eager: true }));
	expect(sources.length).toBeGreaterThan(50);
	expect(sources.filter(([, text]) => /\{@html|innerHTML|insertAdjacentHTML|srcdoc/.test(text)).map(([path]) => path)).toEqual([]);
});
