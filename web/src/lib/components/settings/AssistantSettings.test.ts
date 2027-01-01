import { fireEvent, render, screen } from '@testing-library/svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import AssistantSettings from './AssistantSettings.svelte';

const network = { origin: 'https://archive.example.com', hostname: 'archive.example.com' };
const loopback = { origin: 'http://127.0.0.1:8080', hostname: '127.0.0.1' };
const choose = (name: string) => fireEvent.click(screen.getByRole('radio', { name }));
const chosen = (name: string) => screen.getByRole('radio', { name }).getAttribute('aria-checked');

describe('AssistantSettings', () => {
  it('starts remote and read only on a network address, and keeps choices across clients', async () => {
    vi.stubGlobal('navigator', { clipboard: { writeText: async () => {} } });
    onTestFinished(() => void vi.unstubAllGlobals());
    // Without timers, "Copied" can clear only when new code remounts the block.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    onTestFinished(() => void vi.useRealTimers());
    const { container } = render(AssistantSettings, network);
    expect(chosen('Another device')).toBe('true');
    expect(chosen('Read only')).toBe('true');
    expect(container.querySelector('pre')?.textContent).toContain("claude mcp add --transport http --scope user msgvault 'https://archive.example.com/mcp'");
    expect(screen.getByRole('note').textContent).toContain('The /mcp address is read-only.');
    expect(screen.getByText(/^Before you use this setup, set MSGVAULT_API_KEY/).nextElementSibling?.textContent).toContain('in bash or zsh');
    expect(screen.queryByText(/This address works only/)).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'Copy setup' }));
    expect(await screen.findByRole('button', { name: 'Copied' })).toBeDefined();
    await choose('Read and write');
    await choose('Codex');
    expect(screen.getByRole('button', { name: 'Copy setup' })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Copied' })).toBeNull();
    expect(container.querySelector('pre')?.textContent).toContain("--url 'https://archive.example.com/mcp/writes'");
    expect(screen.getByRole('note').textContent).toContain('msgvault serve --mcp-allow-writes');
    expect(screen.getByRole('note').textContent).toContain('MCP protocol 2026-07-28 or newer');
    expect(screen.getByText(/^Before you use this setup/).textContent).toContain(
      'msgvault reads that key from its environment, or from api_key, api_key_file or api_key_env under [server] in config.toml. Otherwise, unless allow_insecure is on, it uses tokens/server-api-key in the data folder, created when it first listens on a network address. If there is no key, set api_key and restart msgvault, because this address refuses every request without one.',
    );

    await choose('Claude Desktop');
    expect(screen.queryByRole('radiogroup', { name: 'Connect from' })).toBeNull();
    expect(screen.queryByRole('radiogroup', { name: 'Access' })).toBeNull();
    await choose('Claude Code');
    expect(chosen('Another device')).toBe('true');
  });

  it('links to a local install and warns that loopback does not reach another device', async () => {
    render(AssistantSettings, loopback);
    expect(screen.queryByText(/This address works only/)).toBeNull();
    await choose('Grok Build (Cursor)');
    expect(screen.getByRole('link', { name: 'Add to Grok Build (Cursor)' }).getAttribute('href')).toMatch(/^cursor:/);
    await choose('Another device');
    expect(screen.getByText(/This address works only on msgvault’s computer/)).toBeDefined();
  });
});
