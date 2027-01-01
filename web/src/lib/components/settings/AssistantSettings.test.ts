import { fireEvent, render, screen } from '@testing-library/svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import AssistantSettings from './AssistantSettings.svelte';

const network = { origin: 'https://archive.example.com', hostname: 'archive.example.com' };
const loopback = { origin: 'http://127.0.0.1:8080', hostname: '127.0.0.1' };
const choose = (name: string) => fireEvent.click(screen.getByRole('radio', { name }));
const chosen = (name: string) => screen.getByRole('radio', { name }).getAttribute('aria-checked');

describe('AssistantSettings', () => {
  it('starts on another device, read only, when opened from a network address', () => {
    const { container } = render(AssistantSettings, network);
    expect(chosen('Another device')).toBe('true');
    expect(chosen('Read only')).toBe('true');
    expect(container.querySelector('pre')?.textContent).toContain("claude mcp add --transport http --scope user msgvault 'https://archive.example.com/mcp'");
    expect(screen.getByRole('note').textContent).toContain('The /mcp address is read-only.');
    expect(screen.getByText(/^Before you use this setup, set MSGVAULT_API_KEY/).nextElementSibling?.textContent).toContain('in bash or zsh');
    expect(screen.queryByText(/This address works only/)).toBeNull();
  });

  it('switches to the write catalog and keeps that choice for another client', async () => {
    vi.stubGlobal('navigator', { clipboard: { writeText: async () => {} } });
    onTestFinished(() => void vi.unstubAllGlobals());
    const { container } = render(AssistantSettings, network);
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
      'The key comes from the server’s environment, or from api_key, api_key_file or api_key_env under [server] in config.toml. If none of those is set, use tokens/server-api-key in the data folder.',
    );
  });

  it('links to the Grok Build install on msgvault’s computer', async () => {
    render(AssistantSettings, loopback);
    await choose('Grok Build (Cursor)');
    expect(screen.getByRole('link', { name: 'Add to Grok Build (Cursor)' }).getAttribute('href'))
      .toMatch(/^cursor:\/\/anysphere\.cursor-deeplink\/mcp\/install\?name=msgvault&config=/);
  });

  it('warns that a loopback address does not reach another device', async () => {
    render(AssistantSettings, loopback);
    expect(screen.queryByText(/This address works only/)).toBeNull();
    await choose('Another device');
    expect(screen.getByText(/This address works only on msgvault’s computer/)).toBeDefined();
  });

  it('hides the place choice for Claude Desktop and restores it afterwards', async () => {
    render(AssistantSettings, network);
    await choose('Claude Desktop');
    expect(screen.queryByRole('radiogroup', { name: 'Connect from' })).toBeNull();
    expect(screen.queryByRole('radiogroup', { name: 'Access' })).toBeNull();
    await choose('Claude Code');
    expect(chosen('Another device')).toBe('true');
  });
});
