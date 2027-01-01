import type { Exchange } from './types.js';

const pad = (n: number) => String(n).padStart(2, '0');

export function time(at: string) {
	const d = new Date(at);
	return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export const date = (at: string) => new Date(at).toLocaleString('en-GB', { dateStyle: 'medium', timeStyle: 'medium' });

/** The time of today, or the day. */
export const when = (at: string) => (new Date(at).toDateString() === new Date().toDateString() ? time(at) : new Date(at).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: '2-digit' }));

/** How long ago, or how long. */
export function span(ms: number) {
	const s = Math.max(0, Math.floor(ms / 1000));
	if (s < 60) return `${s} s`;
	if (s < 3600) return `${Math.floor(s / 60)} min`;
	return s < 86400 ? `${Math.floor(s / 3600)} h` : `${Math.floor(s / 86400)} d`;
}

export function size(bytes: number) {
	if (bytes < 1000) return `${bytes} B`;
	const [n, unit] = bytes < 1e6 ? [bytes / 1000, 'kB'] : [bytes / 1e6, 'MB'];
	return `${n < 100 ? n.toFixed(1) : Math.round(n)} ${unit}`;
}

export const plural = (n: number, what: string) => `${n} ${what}${n === 1 ? '' : 's'}`;

export const millis = (ms: number) => (ms < 10 ? `${ms.toFixed(1)} ms` : `${Math.round(ms)} ms`);

/** Reports whether a method only reads, as the standard has it. */
export const reads = (method: string) => ['GET', 'HEAD', 'OPTIONS'].includes(method);

export function actor(name: string) {
	if (name === 'owner') return 'you';
	if (name === 'proxy') return 'browser';
	return name.replace(/^agent:/, '');
}

/** The address of a server, without the port that its scheme implies. */
export function origin(e: Pick<Exchange, 'scheme' | 'host' | 'port'>) {
	const host = e.host.includes(':') ? `[${e.host}]` : e.host;
	return `${e.scheme}://${host}${e.port === (e.scheme === 'https' ? 443 : 80) ? '' : ':' + e.port}`;
}

export const url = (e: Exchange) => origin(e) + e.path;

export interface Status {
	text: string;
	tone: 'dim' | 'ok' | 'moved' | 'wait' | 'fail';
	why?: string;
}

const ends: Record<string, string> = { unread: 'not read to its end', 'client-closed': 'given up by the browser' };

/** A refusal of access and an error of the server stand out from the other 4xx, mostly pages that do not exist. */
function toneOf(status: number): Status['tone'] {
	if (status >= 500 || status === 401 || status === 403) return 'fail';
	return status >= 400 ? 'wait' : status >= 300 ? 'moved' : 'ok';
}

export function status(e: Exchange): Status {
	if (e.not_sent) return { text: 'not sent', tone: 'fail', why: e.not_sent };
	const why = e.reset ? 'stream reset: ' + e.reset : e.outcome && e.outcome !== 'complete' ? (ends[e.outcome] ?? 'ended by: ' + e.outcome + (e.gave_up_ms === undefined ? '' : `, ${millis(e.gave_up_ms)} after the request`)) : undefined;
	if (e.status) return { text: String(e.status), tone: toneOf(e.status), why };
	if (e.open) return { text: 'open', tone: 'dim' };
	return { text: 'no answer', tone: 'wait', why };
}
