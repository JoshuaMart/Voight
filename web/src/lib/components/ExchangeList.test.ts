import { render } from 'svelte/server';
import { expect, test, vi } from 'vitest';

vi.mock('$app/navigation', () => ({ goto: () => {} }));

const { history } = await import('#lib/history.svelte.js');
const { default: ExchangeList } = await import('./ExchangeList.svelte');

test('why the list no longer follows is said above its rows', () => {
	history.exchanges = [{ id: 'e1', actor: 'owner', at: '2026-01-01T00:00:00Z', method: 'GET', scheme: 'http', host: 'lab.test', port: 80, path: '/', status: 200, response_size: 1 } as never];
	history.error = 'no identity is named "bob"';
	const { body } = render(ExchangeList, { props: { show: () => {}, repeat: () => {} } });
	expect(body).toContain('no identity is named');
});
