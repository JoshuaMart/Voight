// How the bytes of a target become text. Nothing here makes HTML: a piece is always
// shown as text.

import type { Bytes } from './types.js';

export interface Piece {
	text: string;
	kind?: 'dim' | 'strong' | 'value' | 'mark';
}

const strict = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });

/** The bytes as text. Those that are not UTF-8 are written \xNN. */
export function decode(data: Uint8Array): string {
	try {
		return strict.decode(data);
	} catch {
		let out = '';
		for (const c of data) out += c < 0x80 ? String.fromCharCode(c) : '\\x' + c.toString(16).padStart(2, '0');
		return out;
	}
}

export function textOf(bytes: Bytes | undefined): string {
	if (bytes?.text !== undefined) return bytes.text;
	if (!bytes?.base64) return '';
	return decode(Uint8Array.from(atob(bytes.base64), (c) => c.charCodeAt(0)));
}

/**
 * Shows what a line end hides: a request may differ from another by it alone. In the
 * listing of HTTP/2 and in a value, the usual end is a LF, and else it is a CRLF.
 */
export const lineEnds = (text: string, listing = false) =>
	listing ? text.replace(/\r/g, '\u240d') : text.replace(/\r\n|\r|\n/g, (end) => (end === '\r\n' ? '\n' : end === '\n' ? '\u240a\n' : '\u240d'));

/** Reads back what [lineEnds] wrote, or what was typed in its place. */
export const fromLineEnds = (text: string, listing = false) =>
	text.replace(/\u240a\n?|\u240d|\n/g, (end) => (end === '\u240d' ? '\r' : end === '\n' && !listing ? '\r\n' : listing && end[0] === '\u240a' ? end : '\n'));

/** A head, with its names set back from its values. */
export function headPieces(text: string): Piece[] {
	const lines = text.replace(/\r\n/g, '\n').replace(/\n+$/, '').split('\n');
	return lines.flatMap((line, i): Piece[] => {
		const end = i < lines.length - 1 ? '\n' : '';
		if (i === 0) return [{ text: line + end, kind: 'strong' }];
		const colon = line.indexOf(':', 1);
		if (colon < 0) return [{ text: line + end }];
		return [{ text: line.slice(0, colon + 1), kind: 'dim' }, { text: line.slice(colon + 1) + end }];
	});
}

export function isJSON(text: string) {
	if (!/^\s*[{[]/.test(text)) return false;
	try {
		JSON.parse(text);
		return true;
	} catch {
		return false;
	}
}

/** The parts of a JSON document, as they are written. */
export function jsonTokens(text: string): string[] {
	const out: string[] = [];
	for (let at = 0, end = 0; at < text.length; at = end) {
		end = at + 1;
		if (text[at] === '"') {
			// A regular expression fails on a text of some megabytes.
			while (end < text.length && text[end] !== '"') end += text[end] === '\\' ? 2 : 1;
			end++;
		} else if (blank.includes(text[at])) continue;
		else if (!marks.includes(text[at])) while (end < text.length && !marks.includes(text[end]) && !blank.includes(text[end]) && text[end] !== '"') end++;
		out.push(text.slice(at, end));
	}
	return out;
}

const [marks, blank] = ['{}[],:', ' \t\r\n'];

/**
 * Indents a JSON document, or returns nothing if it is not one. The values keep their
 * text: parsing them would round the large numbers and drop the names given twice.
 */
export function jsonPieces(text: string): Piece[] | undefined {
	if (!isJSON(text)) return undefined;
	const tokens = jsonTokens(text);
	const out: Piece[] = [];
	const add = (text: string, kind?: Piece['kind']) => {
		const last = out.at(-1);
		if (last && last.kind === kind) last.text += text;
		else out.push({ text, kind });
	};
	let depth = 0;
	const line = () => '\n' + '  '.repeat(depth);
	tokens.forEach((token, i) => {
		const next = tokens[i + 1];
		switch (token) {
			case '{':
			case '[':
				add(token);
				if (next !== '}' && next !== ']') {
					depth++;
					add(line());
				}
				break;
			case '}':
			case ']':
				if (tokens[i - 1] !== '{' && tokens[i - 1] !== '[') {
					depth--;
					add(line());
				}
				add(token);
				break;
			case ',':
				add(',' + line());
				break;
			case ':':
				add(': ');
				break;
			default:
				add(token, next === ':' ? 'dim' : token[0] === '"' ? 'value' : undefined);
		}
	});
	return out;
}

/** Marks the places where one of the texts is. */
export function mark(pieces: Piece[], texts: string[]): Piece[] {
	const wanted = texts.filter((t) => t.length > 1).sort((a, b) => b.length - a.length);
	if (wanted.length === 0) return pieces;
	const pattern = new RegExp('(' + wanted.map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|') + ')');
	return pieces.flatMap((piece) =>
		piece.kind === 'dim' ? [piece] : piece.text.split(pattern).map((text, i): Piece => ({ text, kind: i % 2 ? 'mark' : piece.kind }))
	).filter((piece) => piece.text !== '');
}
