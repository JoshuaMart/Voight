import { goto } from '$app/navigation';
import { repeater } from './repeater.svelte.js';

/** Opens an exchange in the repeater, and sends it at once if it is as an account. */
export async function repeat(id: string, as = '') {
	const tab = await repeater.openID(id, as);
	await goto('/repeater');
	if (as) tab.send();
}

/** Runs what a key does on a list, unless the key is for a field, a menu or a button. */
export function keyed(event: KeyboardEvent, actions: Record<string, () => void>) {
	if (event.defaultPrevented) return; // a list that drops down took it, and the focus stays on its button
	const target = event.target as HTMLElement;
	if (event.metaKey || event.ctrlKey || event.altKey || document.querySelector('[role=dialog], [role=menu]')) return;
	if (/^(INPUT|TEXTAREA)$/.test(target.tagName)) {
		if (event.key === 'Escape') target.blur();
		return;
	}
	if (target.closest('[role=tablist], [role=listbox][data-slot], [role=separator]')) return;
	if (event.key === ' ' && target.closest('button:not([data-row])')) return;
	const action = actions[event.key];
	if (action) {
		event.preventDefault();
		action();
	}
}

/** Closes a form with Escape. To attach to it. */
export const escapes = (close: () => void) => (form: HTMLElement) => {
	const key = (event: KeyboardEvent) => event.key === 'Escape' && close();
	form.addEventListener('keydown', key);
	return () => form.removeEventListener('keydown', key);
};
