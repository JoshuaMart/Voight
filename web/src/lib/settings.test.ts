import { expect, test } from 'vitest';
import { changeWords, listOf, rateOf, ruleOf, ruleWords, takable } from './settings.js';
import type { Change, Rule } from './types.js';

test('what is typed is read', () => {
	expect(listOf(' lab.test, *.lab.test\nother.test ')).toEqual(['lab.test', '*.lab.test', 'other.test']);
	expect(listOf('')).toEqual([]);
	expect([rateOf('20'), rateOf('0,5'), rateOf(''), rateOf('fast'), rateOf('-1'), rateOf('.')]).toEqual([20, 0.5, 0, undefined, undefined, undefined]);
});

test('rules say what they do', () => {
	const words = (r: Partial<Rule>) => ruleWords({ on: 'request', part: 'header', action: 'add', name: 'X-Role', ...r });
	expect(words({ with: 'admin', if: { host: 'lab.test', type: 'json' } })).toBe('On a request, add the header X-Role with “admin”, if host lab.test and content type json');
	expect(words({ action: 'remove' })).toBe('On a request, remove the header X-Role');
	expect(words({ action: 'replace', with: 'a' })).toBe('On a request, replace the value of the header X-Role with “a”');
	expect(words({ on: 'response', part: 'body', action: 'replace', find: 'a+', regexp: true, with: 'b' })).toBe('On a response, replace what matches “a+” with “b” in the body');
});

test('a rule keeps only what its action uses', () => {
	const typed: Rule = { on: 'request', part: 'body', action: 'replace', name: 'X', find: 'a', regexp: false, with: '', if: { host: ' lab.test ', status: '200', path: '' } };
	expect(JSON.parse(JSON.stringify(ruleOf(typed)))).toEqual({ on: 'request', part: 'body', action: 'replace', find: 'a', with: '', if: { host: 'lab.test' } });
	expect(JSON.parse(JSON.stringify(ruleOf({ ...typed, part: 'header', action: 'add' })))).toEqual({ on: 'request', part: 'header', action: 'add', name: 'X', with: '', if: { host: 'lab.test' } });
});

test('changes say what they did', () => {
	const words = (name: string, value: unknown) => changeWords({ id: 1, name, value, actor: 'owner', at: '' } satisfies Change);
	expect(words('scope', { allowed: ['a.test'], excluded: ['b.a.test'] })).toBe('Scope: a.test, except b.a.test');
	expect(words('scope', {})).toBe('Scope: every host');
	expect(words('rate', 0)).toBe('Rate: no limit');
	expect(words('route 3', { id: 3, host: 'a.test', template: { path: '/users/{id}', values: { 2: 'id' } } })).toBe('Route corrected: /users/{id}');
	expect(words('route 3', null)).toBe('Correction 3 of a route removed');
	expect(words('rule r2', null)).toBe('Rule r2 removed');
	expect(words('identity bob', { name: 'bob', hosts: ['a.test'], cookies: ['session'], from: ['e12'] })).toBe('Account bob: cookie session, from e12');
});

test('what may tell who sent an exchange', () => {
	const fields = [{ part: 'cookie', name: 'theme' }, { part: 'cookie', name: 'session' }, { part: 'header', name: 'Authorization' }, { part: 'header', name: 'Cookie' }, { part: 'header', name: 'X-Api-Key' }, { part: 'header', name: 'Accept' }];
	const head = 'HTTP/1.1 200 OK\r\nSet-Cookie: session=new; Path=/\r\nset-cookie: old=; Max-Age=0\r\nX-Token: 1\r\n\r\n';
	expect(takable(fields, head).map((p) => [p.take, p.likely])).toEqual([
		['authorization', true], ['header.X-Api-Key', true], ['set-cookie.session', true], ['cookie.theme', false], ['cookie.session', false], ['response-header.X-Token', false]
	]);
});
