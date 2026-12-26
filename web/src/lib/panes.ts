// The sizes of the panes, kept from one visit to the next.

type Sizes = Record<string, { layout: number[] }>;

const read = (text: string | null): Sizes => {
	try {
		return JSON.parse(text ?? '{}');
	} catch {
		return {};
	}
};

/**
 * What to keep of the sizes: those of a list that is hidden are replaced by the last ones
 * that showed it. An exchange that opens would else hide the list again.
 */
export function shownSizes(now: string, before: string | null): string {
	const known = read(before);
	const shown = (sizes?: { layout: number[] }) => !!sizes && sizes.layout[0] !== 0;
	return JSON.stringify(Object.fromEntries(Object.entries(read(now)).flatMap(([panes, sizes]) => (shown(sizes) ? [[panes, sizes]] : shown(known[panes]) ? [[panes, known[panes]]] : []))));
}

export const sizes = {
	getItem: (name: string) => localStorage.getItem(name),
	setItem: (name: string, value: string) => localStorage.setItem(name, shownSizes(value, localStorage.getItem(name)))
};
