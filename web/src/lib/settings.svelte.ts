import { call } from './api.js';
import { project } from './project.svelte.js';
import type { Certificate, Change, Configuration, OOB, ProxyStatus } from './types.js';

/** The settings of the project, and what goes on in the proxy. */
class Settings {
	config = $state.raw<Configuration>();
	proxy = $state.raw<ProxyStatus>();
	certificate = $state.raw<Certificate>();
	oob = $state.raw<OOB>();
	/** The changes older than those of the configuration, as far as they were asked for. */
	older = $state.raw<Change[]>([]);
	left = $state(0);
	error = $state('');

	#reading = false; // older changes are on their way
	#turn = 0; // an answer older than the last change is not shown

	async refresh() {
		const turn = this.#turn;
		try {
			const [config, proxy] = await Promise.all([call<Configuration>('configure', { history: true }), call<ProxyStatus>('proxy')]);
			if (turn === this.#turn) this.#take(config);
			this.proxy = proxy;
			this.error = '';
		} catch (e) {
			this.error = (e as Error).message;
		}
	}

	/** Reads what does not change with the project. Asking for the hooks reads the Hookd server. */
	async once() {
		const [certificate, oob] = await Promise.allSettled([call<Certificate>('proxy/certificate'), call<OOB>('oob')]);
		if (certificate.status === 'fulfilled') this.certificate = certificate.value;
		if (oob.status === 'fulfilled') this.oob = oob.value;
	}

	/**
	 * Changes what is given in the project that it was written for, and returns why it was
	 * refused. A field that leaves the page because another project opened still says that it
	 * changed.
	 */
	async change(request: Record<string, unknown>, name: string): Promise<string> {
		if (name !== project.name || name !== this.config?.project) return 'Another project is open now: nothing was saved.';
		this.#turn++;
		try {
			const config = await call<Configuration>('configure', { ...request, history: true });
			this.#turn++;
			this.#take(config);
			return '';
		} catch (e) {
			return (e as Error).message;
		}
	}

	async more() {
		if (this.#reading) return;
		this.#reading = true;
		try {
			const of = this.config?.project;
			for (;;) {
				const last = this.#last;
				if (!last) return;
				const { changes = [], changes_left = 0 } = await call<Configuration>('configure', { history: true, before: last });
				if (of !== this.config?.project) return;
				if (last !== this.#last) continue; // a new change pushed another one out of the first page
				[this.older, this.left] = [[...this.older, ...changes], changes_left];
				return;
			}
		} catch (e) {
			this.error = (e as Error).message;
		} finally {
			this.#reading = false;
		}
	}

	/** The oldest change that is listed. */
	get #last() {
		return (this.older.at(-1) ?? this.config?.changes?.at(-1))?.id;
	}

	#take(config: Configuration) {
		if (config.project !== this.config?.project) this.older = [];
		const changes = config.changes ?? [];
		if (this.older.length === 0) this.left = config.changes_left ?? 0;
		// Those that a new change pushed out of the first page.
		else this.older = [...(this.config?.changes ?? []), ...this.older].filter((c) => c.id < changes.at(-1)!.id);
		this.config = config;
	}
}

export const settings = new Settings();
