// The environment of a test whose effects run: they do nothing in code made for a server.
export default { name: 'effects', viteEnvironment: 'client', setup: () => ({ teardown() {} }) };
