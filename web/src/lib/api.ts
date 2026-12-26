// The calls to the daemon. They are those of the CLI.

const stored = 'voight-token';

let token = '';

/**
 * Takes the token that "voight ui" put in the address, and removes it from there.
 * Reports whether the token is another one than before.
 */
export function takeToken(): boolean {
	const given = new URLSearchParams(location.hash.slice(1)).get('token');
	if (given) {
		localStorage.setItem(stored, given);
		history.replaceState(history.state, '', location.pathname + location.search);
	}
	const before = token;
	token = localStorage.getItem(stored) ?? '';
	return token !== before;
}

/** A call that did not do what it was for. */
export class CallError extends Error {
	constructor(
		message: string,
		readonly status: number,
		/** Those recorded for a send that did not leave. */
		readonly exchanges: string[] = []
	) {
		super(message);
	}
}

/** Reports whether the daemon refused the token, or never got one. */
export const isRefused = (error: unknown) => error instanceof CallError && error.status === 401;

async function post(name: string, request: unknown, signal?: AbortSignal) {
	const answer = await fetch('/api/' + name, {
		method: 'POST',
		headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json', Accept: 'application/json' },
		body: JSON.stringify(request),
		signal
	});
	if (!answer.ok) {
		const text = await answer.text();
		let message = text.trim();
		let exchanges: string[] | undefined;
		try {
			({ message, exchanges } = JSON.parse(text).error);
		} catch {
			// a refusal before the call is plain text
		}
		throw new CallError(message, answer.status, exchanges);
	}
	return answer;
}

export async function call<Answer>(name: string, request: unknown = {}, signal?: AbortSignal): Promise<Answer> {
	return (await post(name, request, signal)).json();
}

export interface Raw {
	data: Uint8Array;
	cut: boolean;
	note: string;
}

/** Reads a side of an exchange as it was on the wire. */
export async function raw(id: string, side: 'request' | 'response', signal?: AbortSignal): Promise<Raw> {
	const answer = await post('raw', { id, side }, signal);
	return {
		data: new Uint8Array(await answer.arrayBuffer()),
		cut: answer.headers.has('Voight-Cut'),
		note: answer.headers.get('Voight-Note') ?? ''
	};
}

/** Calls back at once, then each time the project changes, until the daemon stops. */
export const watch = (changed: (project: string) => void, signal: AbortSignal) => stream<{ project: string }>('events', {}, (e) => changed(e.project), signal);

/** Makes a call that answers with events, until the daemon ends it. */
export async function stream<Event>(name: string, request: unknown, each: (event: Event) => void, signal: AbortSignal) {
	const answer = await post(name, request, signal);
	const reader = answer.body!.pipeThrough(new TextDecoderStream()).getReader();
	let pending = '';
	for (;;) {
		const { done, value } = await reader.read();
		if (done) return;
		const events = (pending + value).split('\n\n');
		pending = events.pop()!;
		for (const event of events) each(JSON.parse(event.replace(/^data: /, '')));
	}
}
