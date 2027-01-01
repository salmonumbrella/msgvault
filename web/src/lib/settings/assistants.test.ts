import { expect, it } from 'vitest';
import { ASSISTANT_CLIENTS, assistantSetup, defaultPlace, mcpEndpoint } from './assistants';

const origin = 'https://archive.example.com';
const stdio = { command: 'msgvault', args: ['mcp'] };

it('defaults to local only for loopback hosts', () => {
  for (const host of ['localhost', 'localhost.', 'app.localhost', '127.0.0.1', '127.7.8.9', '[::1]']) {
    expect(defaultPlace(host)).toBe('local');
  }
  for (const host of ['archive.example.com', '127.example.com', 'notlocalhost']) {
    expect(defaultPlace(host)).toBe('remote');
  }
});

it('offers remote setup for every client except Claude Desktop', () => {
  for (const client of ASSISTANT_CLIENTS) {
    expect(client.places).toEqual(client.id === 'claude-desktop' ? ['local'] : ['local', 'remote']);
    for (const place of client.places) {
      expect(assistantSetup(client.id, place, 'read', origin).steps.trim()).not.toBe('');
    }
  }
});

it('builds local commands without a daemon address', () => {
  for (const [id, code] of [
    ['claude-code', 'msgvault agent setup --agent claude'],
    ['codex', 'msgvault agent setup --agent codex'],
    ['antigravity', 'agy mcp add msgvault msgvault mcp'],
    ['other', 'msgvault mcp'],
  ] as const) {
    expect(assistantSetup(id, 'local', 'write', origin)).toMatchObject({ language: 'sh', code });
  }
});

it('names the local config file and explains how to resolve the executable', () => {
  for (const [id, file] of [
    ['claude-desktop', 'claude_desktop_config.json'],
    ['cursor', '~/.cursor/mcp.json'],
    ['vscode', '~/.copilot/mcp-config.json'],
  ] as const) {
    const setup = assistantSetup(id, 'local', 'read', origin);
    expect(setup.steps).toContain(file);
    expect(setup.steps).toContain('full path');
    const msgvault = id === 'vscode' ? { type: 'stdio', ...stdio, tools: ['*'] } : stdio;
    expect(setup.code).toBe(JSON.stringify({ mcpServers: { msgvault } }, null, 2));
  }
});

it('encodes only local stdio servers in install links', () => {
  for (const { id, places } of ASSISTANT_CLIENTS) {
    for (const place of places) {
      const { install } = assistantSetup(id, place, 'write', origin);
      if (place === 'local' && id === 'cursor') {
        expect(install?.href).toBe(
          'cursor://anysphere.cursor-deeplink/mcp/install?name=msgvault&config=' +
            encodeURIComponent(btoa(JSON.stringify(stdio))),
        );
      } else if (place === 'local' && id === 'vscode') {
        expect(install?.href).toBe(
          'vscode:mcp/install?' +
            encodeURIComponent(JSON.stringify({ name: 'msgvault', type: 'stdio', ...stdio, tools: ['*'] })),
        );
      } else {
        expect(install).toBeUndefined();
      }
    }
  }
});

it('selects the native catalog and preserves each CLI’s key expansion rules', () => {
  expect(mcpEndpoint(origin, 'read')).toBe(origin + '/mcp');
  expect(mcpEndpoint(origin, 'write')).toBe(origin + '/mcp/writes');
  const claude = assistantSetup('claude-code', 'remote', 'read', origin);
  expect(claude.steps).toContain('claude mcp remove --scope user msgvault');
  expect(claude.code).toBe(
    "claude mcp add --transport http --scope user msgvault 'https://archive.example.com/mcp' --header 'Authorization: Bearer ${MSGVAULT_API_KEY}'",
  );
  expect(assistantSetup('codex', 'remote', 'write', origin).code).toBe(
    "codex mcp add msgvault --url 'https://archive.example.com/mcp/writes' --bearer-token-env-var MSGVAULT_API_KEY",
  );
  const agy = assistantSetup('antigravity', 'remote', 'read', origin);
  expect(agy.code).toBe(
    `agy mcp add --header "Authorization: Bearer \${MSGVAULT_API_KEY:?}" msgvault 'https://archive.example.com/mcp'`,
  );
  expect(agy.steps).toContain('~/.gemini/config/mcp_config.json');
  for (const id of ['claude-code', 'codex', 'antigravity', 'other'] as const) {
    expect(assistantSetup(id, 'remote', 'read', origin).steps).toContain('in bash or zsh on the other device');
  }
});

it('uses client-specific environment references in remote JSON', () => {
  const url = origin + '/mcp/writes';
  for (const id of ['cursor', 'vscode'] as const) {
    const setup = assistantSetup(id, 'remote', 'write', origin);
    const msgvault = id === 'cursor'
      ? { url, headers: { Authorization: 'Bearer ${env:MSGVAULT_API_KEY}' } }
      : { type: 'http', url, headers: { Authorization: 'Bearer ${MSGVAULT_API_KEY}' }, tools: ['*'] };
    expect(JSON.parse(setup.code)).toEqual({ mcpServers: { msgvault } });
  }
});

it('checks other remote clients with an authenticated initialize request', () => {
  const { code } = assistantSetup('other', 'remote', 'read', origin);
  expect(code).toContain("curl 'https://archive.example.com/mcp'");
  expect(code).toContain('-H "Authorization: Bearer ${MSGVAULT_API_KEY}"');
  expect(code).toContain('"method":"initialize"');
});
