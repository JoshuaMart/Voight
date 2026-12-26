import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vite';

// The daemon that the development server talks to.
const daemon = process.env.VOIGHT_ADDRESS ?? '127.0.0.1:8484';

export default defineConfig({
	plugins: [
		tailwindcss(),
		sveltekit({
			compilerOptions: {
				runes: ({ filename }) => (filename.split(/[/\\]/).includes('node_modules') ? undefined : true)
			},
			// dist/ has a file of its own, so that go:embed finds the folder without a build.
			adapter: adapter({ pages: 'dist/site', fallback: 'index.html' }),
			// The policy of the page. The server adds what a page cannot say itself.
			csp: {
				mode: 'hash',
				directives: {
					'default-src': ['none'],
					'script-src': ['self'],
					'style-src': ['self', 'unsafe-inline'],
					'font-src': ['self'],
					'img-src': ['self'],
					'connect-src': ['self'],
					'base-uri': ['none'],
					'form-action': ['none']
				}
			}
		})
	],
	server: {
		// The API refuses a host that is not its own.
		proxy: { '/api': { target: `http://${daemon}`, changeOrigin: true } }
	}
});
