import type { Parameter, Route } from './types.js';

/** What a parameter is called: its name, or its part for one without a name. */
export const nameOf = (p: { part: string; name?: string }) => p.name || p.part;

/** Those left to try, then the others, each with how many are not listed. */
export function split(r: Route): { left: Parameter[]; moreLeft: number; tried: Parameter[]; moreTried: number } {
	const left = r.parameters.filter((p) => !p.tried);
	const tried = r.parameters.filter((p) => p.tried);
	return { left, moreLeft: r.not_tried - left.length, tried, moreTried: r.parameter_count - r.not_tried - tried.length };
}

/** The statuses that an identity got, those answered first. */
export const statusesOf = (statuses: Record<string, number>) =>
	Object.keys(statuses)
		.map(Number)
		.sort((a, b) => (a || 1000) - (b || 1000))
		.map((s) => (s ? String(s) : 'no answer'));

/** The address of a route, without the port that its scheme implies. */
export function origin(r: Pick<Route, 'scheme' | 'host' | 'port'>) {
	const host = r.host.includes(':') ? `[${r.host}]` : r.host;
	return `${r.scheme}://${host}${r.port === (r.scheme === 'https' ? 443 : 80) ? '' : ':' + r.port}`;
}

/** What tells a route from the others. */
export const keyOf = (r: Route) => `${origin(r)} ${r.method} ${r.path}`;

/** A list and what follows it, without those that a change of the project put in both. */
export function joined(first: Route[], then: Route[]): Route[] {
	const known = new Set(first.map(keyOf));
	return [...first, ...then.filter((r) => !known.has(keyOf(r)))];
}

/** The routes that one can be merged with: on the same server, a path that differs at one place. */
export function mergeable(route: Route, all: Route[]): Route[] {
	const own = route.path.split('/');
	const seen = new Set([route.path]);
	return all.filter((r) => {
		const segments = r.path.split('/');
		const other = segments.filter((s, i) => s !== own[i]);
		return origin(r) === origin(route) && segments.length === own.length && other.length === 1 && other[0] && own.at(-1) !== '' === (segments.at(-1) !== '') && !seen.has(r.path) && seen.add(r.path);
	});
}
