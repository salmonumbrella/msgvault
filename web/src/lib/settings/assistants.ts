import { shellQuote } from './shell-quote';

export type AssistantPlace = 'local' | 'remote';
export type AssistantAccess = 'read' | 'write';

const both: readonly AssistantPlace[] = ['local', 'remote'];
export const ASSISTANT_CLIENTS = [
  { id: 'claude-code', label: 'Claude Code', places: both },
  { id: 'codex', label: 'Codex', places: both },
  { id: 'claude-desktop', label: 'Claude Desktop', places: ['local'] as readonly AssistantPlace[] },
  { id: 'cursor', label: 'Grok Build (Cursor)', places: both },
  { id: 'vscode', label: 'VS Code', places: both },
  { id: 'antigravity', label: 'Antigravity CLI', places: both },
  { id: 'other', label: 'Other', places: both },
] as const;

export type AssistantClientID = (typeof ASSISTANT_CLIENTS)[number]['id'];

interface AssistantSetup {
  steps: string;
  code: string;
  language: 'sh' | 'json';
  install?: { label: string; href: string };
}

export function defaultPlace(hostname: string): AssistantPlace {
  if (/(^|\.)localhost\.?$/.test(hostname)) return 'local';
  return /^127(\.\d{1,3}){3}$/.test(hostname) || hostname === '[::1]'
    ? 'local'
    : 'remote';
}

export function mcpEndpoint(origin: string, access: AssistantAccess): string {
  return origin + (access === 'write' ? '/mcp/writes' : '/mcp');
}

const stdio = { command: 'msgvault', args: ['mcp'] };
const bearer = 'Bearer ${MSGVAULT_API_KEY}';
const header = 'Authorization: ' + bearer;

function config(file: string, msgvault: object): AssistantSetup {
  const local = 'command' in msgvault;
  const hint = local
    ? "If the app can't find msgvault, use its full path for the command."
    : 'Set MSGVAULT_API_KEY in the app’s environment.';
  return {
    steps: `${local ? 'On msgvault’s computer, add' : 'Add'} this server to ${file}. ${hint}`,
    language: 'json',
    code: JSON.stringify({ mcpServers: { msgvault } }, null, 2),
  };
}

export function assistantSetup(
  client: AssistantClientID,
  place: AssistantPlace,
  access: AssistantAccess,
  origin: string,
): AssistantSetup {
  const local = place === 'local';
  const url = mcpEndpoint(origin, access);
  const endpoint = shellQuote(url, 'posix');
  const steps = local ? 'Run this command on msgvault’s computer.' : 'Run this command in bash or zsh on the other device.';

  switch (client) {
    case 'claude-code':
      return {
        steps: local
          ? steps
          : `${steps} If msgvault is already added, run claude mcp remove --scope user msgvault first.`,
        language: 'sh',
        code: local
          ? 'msgvault agent setup --agent claude'
          : `claude mcp add --transport http --scope user msgvault ${endpoint} --header '${header}'`,
      };
    case 'codex':
      return {
        steps,
        language: 'sh',
        code: local
          ? 'msgvault agent setup --agent codex'
          : `codex mcp add msgvault --url ${endpoint} --bearer-token-env-var MSGVAULT_API_KEY`,
      };
    case 'claude-desktop':
      return config('claude_desktop_config.json, then restart Claude Desktop', stdio);
    case 'cursor': {
      const file = '~/.cursor/mcp.json';
      if (!local) {
        return config(file, { url, headers: { Authorization: 'Bearer ${env:MSGVAULT_API_KEY}' } });
      }
      const encoded = encodeURIComponent(btoa(JSON.stringify(stdio)));
      return {
        ...config(file, stdio),
        install: {
          label: 'Add to Grok Build (Cursor)',
          href: `cursor://anysphere.cursor-deeplink/mcp/install?name=msgvault&config=${encoded}`,
        },
      };
    }
    case 'vscode': {
      const file = 'mcp-config.json in $COPILOT_HOME, or ~/.copilot/mcp-config.json if that is unset';
      if (!local) {
        return config(file, { type: 'http', url, headers: { Authorization: bearer }, tools: ['*'] });
      }
      const server = { type: 'stdio', ...stdio, tools: ['*'] };
      return {
        ...config(file, server),
        install: {
          label: 'Add to VS Code',
          href: 'vscode:mcp/install?' + encodeURIComponent(JSON.stringify({ name: 'msgvault', ...server })),
        },
      };
    }
    case 'antigravity':
      return {
        steps: local
          ? steps
          : `${steps} The shell expands MSGVAULT_API_KEY and Antigravity saves the key in ~/.gemini/config/mcp_config.json.`,
        language: 'sh',
        code: local ? 'agy mcp add msgvault msgvault mcp' : `agy mcp add --header "Authorization: Bearer \${MSGVAULT_API_KEY:?}" msgvault ${endpoint}`,
      };
    case 'other':
      if (local) {
        return { steps: 'Run msgvault mcp as a stdio MCP server.', language: 'sh', code: 'msgvault mcp' };
      }
      return {
        steps: 'Run this command in bash or zsh on the other device to check the connection.',
        language: 'sh',
        code: [
          `curl ${endpoint}`,
          `-H "${header}"`,
          "-H 'Content-Type: application/json'",
          "-H 'Accept: application/json, text/event-stream'",
          `-d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'`,
        ].join(' \\\n  '),
      };
  }
}
