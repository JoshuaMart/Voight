import { expect, test } from 'vitest';
import { origin } from './format.js';
import { mergeable, split, statusesOf } from './sitemap.js';
import type { Route } from './types.js';

const route = (path: string, more: Partial<Route> = {}): Route => ({
	example: 'e1', scheme: 'https', host: 'lab.test', port: 443, method: 'GET', path, exchanges: 1, called: [], replays: 0, parameters: [], parameter_count: 0, not_tried: 0, ...more
});

test('what is left comes apart from what was tried, and what is not listed is counted', () => {
	const parameters = [{ part: 'path', name: '{id}', tried: 2 }, { part: 'query', name: 'q', tried: 0 }];
	expect(split(route('/a/{id}', { parameters, parameter_count: 9, not_tried: 6 }))).toEqual({ left: [parameters[1]], moreLeft: 5, tried: [parameters[0]], moreTried: 2 });
});

test('no answer comes last', () => {
	expect(statusesOf({ 0: 1, 403: 2, 200: 5 })).toEqual(['200', '403', 'no answer']);
});

test('a usual port is not written', () => {
	expect(origin(route('/'))).toBe('https://lab.test');
	expect(origin(route('/', { scheme: 'http', host: '::1', port: 8080 }))).toBe('http://[::1]:8080');
});

test('only paths of one server that differ at one place merge, each once', () => {
	const all = [route('/a/x'), route('/pages/contact'), route('/pages/contact', { method: 'POST' }), route('/pages/about'), route('/pages'), route('/pages/'), route('/pages/x', { host: 'other.test' })];
	expect(mergeable(route('/pages/about'), all).map((r) => r.path)).toEqual(['/pages/contact']);
	expect(mergeable(route('/pages/'), all)).toEqual([]); // the page of all of them
});
