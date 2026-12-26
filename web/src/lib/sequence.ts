// What a sequence did, as the lines of its page.

import { millis } from './format.js';
import type { Connection, Exchange, Sequence, Span, Step } from './types.js';

/** What a step was for, and what is wrong with what became of it. */
export function describe(t: Step, count = 1): { text: string; wrong?: string } {
	const wrong: string[] = [];
	const done = t.start_ms !== undefined; // else it runs, or never did
	let text = t.kind;
	switch (t.kind) {
		case 'send':
			text = `send ${bytes(t.size ?? 0)}${(t.writes ?? 0) > 1 ? ` in ${t.writes} writes` : ''}`;
			if (t.split?.length && t.ms) text += `, ${millis(t.ms)} apart`;
			if (done && t.written === undefined) wrong.push('nobody knows how much left');
			else if (done && t.written !== undefined && t.written < (t.size ?? 0)) wrong.push(`${bytes(t.written)} left`);
			break;
		case 'read':
			text = `read ${done ? `${t.got ?? 0} of ` : ''}${plural(t.responses ?? 0, 'response')}`;
			break;
		case 'sleep':
			text = 'sleep ' + millis(t.ms ?? 0);
			break;
		case 'signal':
		case 'wait':
		case 'barrier':
			text += ' ' + t.name;
			break;
		case 'request':
			text = 'request' + (count > 1 ? ` \u00d7 ${count}` : '');
			if (t.stream) text += count > 1 ? `, from stream ${t.stream}` : ` on stream ${t.stream}`;
			if (t.hold) text += ', end held';
			if (t.ignore_window) text += ', whatever the window';
			if (t.unsent) wrong.push(`${bytes(t.unsent)} of the body did not leave`);
			break;
		case 'release':
			if (!done) break;
			text = `release ${plural(t.released ?? 0, 'end')}, ${bytes(t.bytes ?? 0)}`;
			if (t.packets) text += ` in ${plural(t.packets, 'packet')}`;
			if ((t.packets ?? 0) > 1) wrong.push('they did not arrive together: hold fewer requests');
			if (t.early) wrong.push(`${t.early} had their answer already: the target does not wait for the end of a request`);
			break;
		case 'frames':
			text = 'frames ' + (t.frames ?? []).join(', ');
			if (t.written !== undefined && t.written < (t.size ?? 0)) wrong.push(`${bytes(t.written)} of ${t.size} left`);
	}
	if (t.outcome && t.outcome !== 'complete' && t.outcome !== 'skipped') wrong.push(outcomes[t.outcome] ?? t.outcome);
	if (t.error) wrong.push(t.error);
	return { text, wrong: wrong.join(', ') || undefined };
}

const outcomes: Record<string, string> = { timeout: 'its time was over', closed: 'the target closed', reset: 'the target reset the connection' };

const plural = (n: number, what: string) => `${n} ${what}${n === 1 ? '' : 's'}`;
const bytes = (n: number) => plural(n, 'byte');

/** Requests in a row that went the same way take one line. */
const alike = (a: Step, b: Step) =>
	a.kind === 'request' && b.kind === 'request' && a.outcome === b.outcome && a.error === b.error && a.size === b.size && a.hold === b.hold &&
	a.ignore_window === b.ignore_window && a.unsent === b.unsent && (a.start_ms === undefined) === (b.start_ms === undefined);

export type Row =
	| { kind: 'step'; key: string; start?: number; end?: number; text: string; wrong?: string }
	| { kind: 'exchange'; key: string; start?: number; exchange: Exchange; span: Span; on: string };

/** The lines of a connection: how it opened, then its steps. */
export function stepsOf(c: Connection): Row[] {
	const rows: Row[] = [];
	if (c.ready_ms !== undefined) rows.push({ kind: 'step', key: 'open', start: c.ready_ms - (c.open_ms ?? 0), end: c.ready_ms, text: 'open' });
	for (let i = 0; i < c.steps.length; ) {
		let last = i;
		while (last + 1 < c.steps.length && alike(c.steps[i], c.steps[last + 1])) last++;
		const step = c.steps[i];
		rows.push({ kind: 'step', key: 'step ' + i, start: step.start_ms, end: c.steps[last].end_ms, ...describe(step, last - i + 1) });
		i = last + 1;
	}
	return rows;
}

const exchangeRow = (e: Sequence['exchanges'][number], on = ''): Row => ({ kind: 'exchange', key: e.id, start: e.span?.sending_ms, exchange: e, span: e.span ?? {}, on });

export interface Section {
	connection?: Connection;
	rows: Row[];
}

/** The parts of the page. With several connections, their answers come first and together: a race is read by comparing them. */
export function sectionsOf(s: Sequence): Section[] {
	const of = new Map(s.connections.flatMap((c) => (c.exchanges ?? []).map((id) => [id, c.id] as const)));
	if (s.connections.length === 1) {
		const [c] = s.connections;
		return [{ connection: c, rows: [...stepsOf(c), ...s.exchanges.map((e) => exchangeRow(e))] }];
	}
	return [...(s.exchanges.length > 0 ? [{ rows: s.exchanges.map((e) => exchangeRow(e, of.get(e.id))) }] : []), ...s.connections.map((c) => ({ connection: c, rows: stepsOf(c) }))];
}

/** When the last thing known happened, in milliseconds: the length of the axis. */
export function lengthOf(s: Sequence, running: number): number {
	const ends = s.connections.flatMap((c) => [c.ready_ms, ...c.steps.map((t) => t.end_ms)]);
	return [...ends, ...s.exchanges.map((e) => e.span?.answered_ms), s.outcome === 'running' ? running : 0].reduce<number>((most, at) => Math.max(most, at ?? 0), 0);
}

/** Counts the answers: "3 × 409, 1 × 200". */
export const countsOf = (statuses: Record<string, number> = {}) =>
	Object.entries(statuses)
		.sort(([, a], [, b]) => b - a)
		.map(([status, n]) => `${n} \u00d7 ${status === '0' ? 'no answer' : status}`)
		.join(', ');
