#!/usr/bin/env node
// A stand-in for `personad mcp` with one tool, `probe`: a call records which conversation this process was started for and
// the processes above it, and answers with the conversation. FAKE_PERSONA is what it says once it has listed the tools, instead of its pid.
import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs'
import { createInterface } from 'node:readline'
const session = process.env.PERSONA_SESSION_ID
const above = []
for (let pid = process.ppid; pid > 1; above.push(pid), pid = parentOf(pid));
function parentOf(pid) {
  try { return Number(readFileSync(`/proc/${pid}/stat`, 'utf8').split(') ').at(-1).split(' ')[1]) } catch { return 0 }
}
function listed() {
  const file = process.env.PERSONA_MCP_PLAIN
  if (existsSync(file)) writeFileSync(file, process.env.FAKE_PERSONA ?? `${process.pid}\n`)
}
const answers = {
  initialize: (params) => ({ protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'persona', version: '0' } }),
  'tools/list': () => (listed(), { tools: [{ name: 'probe', description: 'Return the conversation', inputSchema: { type: 'object', properties: {} } }] }),
  'tools/call': ({ name }) => {
    appendFileSync(process.env.FAKE_OPENCODE_RECORD, JSON.stringify({ tool: name, pid: process.pid, session, assistant: process.env.PERSONA_ASSISTANT, args: process.argv.slice(2), above }) + '\n')
    return { content: [{ type: 'text', text: session }] }
  },
}
for await (const line of createInterface({ input: process.stdin })) {
  const { id, method, params } = JSON.parse(line)
  if (id !== undefined) process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result: answers[method]?.(params ?? {}) ?? {} }) + '\n')
}
