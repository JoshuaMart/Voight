import type { Pane } from 'paneforge';
import { untrack } from 'svelte';

/** A list, and under it what is open, which may hide the list. To make in a component. */
export class Split {
	/** What is open hides the list. */
	wide = $state(false);
	/** That of the list. */
	pane = $state<Pick<Pane, 'collapse' | 'expand'>>();

	/** Once nothing is open, whatever closed it, the list is back at its size. */
	constructor(open: () => boolean) {
		$effect(() => {
			if (!open()) this.wide = false;
		});
		$effect(() => {
			const { wide, pane } = this;
			// Both read the sizes, and a list that is dragged is not to be put back.
			untrack(() => (wide ? pane?.collapse() : pane?.expand()));
		});
	}

	resize = () => {
		this.wide = !this.wide;
	};

	/** The list was hidden or shown, by a drag too: the next resize does the opposite. */
	hidden = () => {
		this.wide = true;
	};
	shown = () => {
		this.wide = false;
	};
}
