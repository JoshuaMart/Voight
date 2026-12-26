import { takeToken } from '#lib/api.js';

// Before the router reads the address.
takeToken();

// A page already open gets its token this way: only the end of its address changes, or
// another tab received it.
addEventListener('hashchange', () => {
	if (takeToken()) location.reload();
});
addEventListener('storage', (event) => {
	if (event.newValue && takeToken()) location.reload();
});
