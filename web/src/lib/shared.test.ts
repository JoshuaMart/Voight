// The rules that the daemon has too. Its own tests read the same cases.

import { expect, test } from 'vitest';
import shared from '../../../testdata/shared.json';
import { accountsOf, hostOf, valueFor } from './draft.js';
import { takable } from './settings.js';
import type { Identity } from './types.js';

test.each(Object.entries(shared.names))('%s is a name that a value replaces: %s', (text, known) => {
	// A name is left for the daemon, which encodes it.
	expect(valueFor('query', text).raw === undefined).toBe(known);
});

test.each(Object.entries(shared.sessions))('the cookie %s may be a session: %s', (name, likely) => {
	expect(takable([{ part: 'cookie', name }], '')[0].likely).toBe(likely);
});

test.each(shared.hosts)('$pattern has $host: $match', ({ pattern, host, match }) => {
	const bob = { name: 'bob', hosts: [pattern] } as Identity;
	expect(accountsOf([bob], hostOf(`https://${host}:8443`))).toEqual(match ? ['bob'] : []);
});
