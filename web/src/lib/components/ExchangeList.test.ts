import { render } from 'svelte/server';
import { expect, test, vi } from 'vitest';

vi.mock('$app/navigation', () => ({ goto: () => {} }));

const { history } = await import('#lib/history.svelte.js');
const { default: ExchangeList } = await import('./ExchangeList.svelte');

test('why the list no longer follows is said above its rows', () => {
	history.all = [{ id: 'e1', actor: 'owner', at: '2026-01-01T00:00:00Z', method: 'GET', scheme: 'http', host: 'lab.test', port: 80, path: '/orders', status: 200, response_size: 1 } as never];
	history.error = 'no identity is named "bob"';
	const { body } = render(ExchangeList, { props: { show: () => {}, repeat: () => {} } });
	const [why, row] = [body.indexOf('no identity is named'), body.indexOf('/orders')];
	expect(why).toBeGreaterThan(-1);
	expect(row).toBeGreaterThan(why);
});
