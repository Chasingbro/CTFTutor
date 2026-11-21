import { createInterface } from 'node:readline';

const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
const pending = new Map();
let nextID = 1;
const send = (frame) => process.stdout.write(`${JSON.stringify(frame)}\n`);
const assistant = (text) => send({ type: 'event', stream: 'stdout', text: JSON.stringify({ type: 'assistant', message: { role: 'assistant', content: [{ type: 'text', text }] } }) });
const call = (name, args = {}) => new Promise((resolve, reject) => {
  const id = nextID++;
  pending.set(id, { resolve, reject });
  send({ type: 'mcp', id, method: 'tools/call', params: { name, arguments: args } });
});

async function run() {
  const response = await call('get_task_brief');
  const brief = response.content ? JSON.parse(response.content[0].text) : response;
  const notes = String(brief.notes ?? '');
  const candidate = brief.candidate ?? /candidate\s*[:=]\s*(\S+)/.exec(notes)?.[1];
  if (brief.wait || notes.includes('mode:cancel')) {
    assistant('waiting');
    await new Promise((resolve) => setTimeout(resolve, 120_000));
    return;
  }
  assistant('Preparing to submit flag for platform verification.');
  await call('submit_flag', { flag: candidate });
  lines.close();
  process.stdin.destroy();
}

let started = false;
lines.on('line', (line) => {
  try {
    const frame = JSON.parse(line);
    if (frame.type === 'start' && !started) {
      started = true;
      run().catch(() => { process.exitCode = 1; lines.close(); process.stdin.destroy(); });
    } else if (frame.type === 'mcp_result' && pending.has(frame.id)) {
      const request = pending.get(frame.id);
      pending.delete(frame.id);
      request.resolve(frame.result);
    } else {
      throw new Error('invalid fixture input');
    }
  } catch {
    process.exitCode = 1;
    lines.close();
    process.stdin.destroy();
  }
});
