// Run only inside test_mcp_tasks_clients.py's isolated demo and model fixture.
import { readFileSync } from 'node:fs';

const { query } = await import(process.argv[2]);
const { mcpServers } = JSON.parse(readFileSync('mcp.json', 'utf8'));
let closeInput;
const done = new Promise(resolve => { closeInput = resolve; });

async function* input() {
  yield { type: 'user', message: { role: 'user', content: process.argv[3] } };
  // A one-shot prompt can close the session before the MCP result arrives.
  await done;
}

const stream = query({
  prompt: input(),
  options: {
    mcpServers, strictMcpConfig: true, settingSources: [], persistSession: false,
    model: 'claude-sonnet-4-6', tools: ['TaskStop'], permissionMode: 'dontAsk',
    allowedTools: ['TaskStop', 'mcp__decklab__read_terminal', 'mcp__decklab__list_devices'],
  },
});
setTimeout(closeInput, 15000).unref();
for await (const event of stream) {
  const { subtype, tool_use_id, summary } = event;
  if (subtype === 'task_progress') console.log(JSON.stringify({ subtype, tool_use_id, summary }));
  if (subtype === 'task_notification') closeInput();
}
