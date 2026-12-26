import { call, isRefused, watch } from './api.js';
import type { Configuration, Identity, ProxyStatus } from './types.js';

/** Waits until the page is seen, or closes. */
const seen = (signal: AbortSignal) =>
	new Promise<void>((done) => {
		if (!document.hidden || signal.aborted) return done();
		const over = new AbortController();
		const look = () => (document.hidden && !signal.aborted) || (over.abort(), done());
		document.addEventListener('visibilitychange', look, { signal: over.signal });
		signal.addEventListener('abort', look, { signal: over.signal });
	});

/** The open project, and the connection that tells when it changes. */
class Project {
	name = $state('');
	scope = $state('');
	identities = $state.raw<Identity[]>([]);
	/** Where the proxy listens, or nothing when it is off or not known yet. */
	proxy = $state<string>();
	/** Why nothing is shown: no token, or no daemon. */
	trouble = $state<'' | 'refused' | 'silent'>('');
	/** Counts the changes of the project, for a page that reads again at each one. */
	version = $state(0);

	#open: ((name: string) => void)[] = [];
	#change: (() => void)[] = [];
	#leave = new Set<() => void>();
	#stale = false;
	#reading = false;

	/** For a store: forgets what it has of another project. Called at once when one is open already. */
	onOpen(reset: (name: string) => void) {
		this.#open.push(reset);
		if (this.name) reset(this.name);
	}

	/** For a store that reads again at each change, whatever the page. */
	onChange(read: () => void) {
		this.#change.push(read);
	}

	/** For a page: what it shows is of a project that another one replaces. Returns how to stop. */
	onLeave(leave: () => void) {
		this.#leave.add(leave);
		return () => void this.#leave.delete(leave);
	}

	/**
	 * Follows the project while the page is seen. A browser opens six connections to Voight
	 * at most, for all its tabs together: hidden ones that kept theirs would block the others.
	 */
	async follow(signal: AbortSignal) {
		for (let pause = 500; !signal.aborted; pause = Math.min(pause * 2, 5000)) {
			await seen(signal);
			const hidden = new AbortController();
			let fresh = true;
			const look = () => document.hidden && hidden.abort();
			document.addEventListener('visibilitychange', look);
			try {
				await watch((name) => {
					pause = 500;
					this.trouble = '';
					// Voight has one address for the proxy until it stops, which ends this stream.
					if (fresh) this.#listens();
					fresh = false;
					if (name !== this.name) this.#opened(name);
					this.version++;
					for (const read of this.#change) read();
					this.#read();
				}, AbortSignal.any([signal, hidden.signal]));
			} catch (e) {
				if (isRefused(e)) {
					this.trouble = 'refused';
					return;
				}
			} finally {
				document.removeEventListener('visibilitychange', look);
			}
			if (signal.aborted) return;
			if (hidden.signal.aborted) continue;
			this.trouble = 'silent';
			await new Promise((over) => setTimeout(over, pause));
		}
	}

	#opened(name: string) {
		const replaced = this.name !== '';
		this.name = name;
		for (const reset of this.#open) reset(name);
		if (replaced) for (const leave of this.#leave) leave();
	}

	async #listens() {
		try {
			this.proxy = (await call<ProxyStatus>('proxy')).address;
		} catch {
			// the next stream asks again
		}
	}

	/** Reads the scope and the accounts. */
	async #read() {
		this.#stale = true;
		if (this.#reading) return;
		this.#reading = true;
		while (this.#stale) {
			this.#stale = false;
			try {
				const c = await call<Configuration>('configure');
				this.identities = c.identities ?? [];
				this.scope = c.allowed?.length ? c.allowed.join(', ') : 'every host in scope';
			} catch {
				// the stream of events tells when the daemon is gone
			}
		}
		this.#reading = false;
	}
}

export const project = new Project();
