import { readDraftSSE } from "./draft-sse.ts";
import assert from "node:assert/strict";
import test from "node:test";

function responseFrom(chunks, status = 200) {
  const encoder = new TextEncoder();
  return new Response(
    new ReadableStream({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
        controller.close();
      },
    }),
    { status, headers: { "Content-Type": "text/event-stream" } },
  );
}

test("reads result across UTF-8, CRLF and chunk boundaries while ignoring comments", async () => {
  const json = JSON.stringify({ status: 200, body: { assistant_text: "题目已识别" } });
  const response = responseFrom([
    ": heartbeat\r\nevent: res",
    `ult\r\ndata: ${json.slice(0, 12)}`,
    `${json.slice(12)}\r\n\r\n`,
  ]);
  assert.deepEqual(await readDraftSSE(response), { assistant_text: "题目已识别" });
});

test("decodes a Chinese character split across byte chunks", async () => {
  const bytes = new TextEncoder().encode('event: result\ndata: {"status":200,"body":{"text":"题"}}\n\n');
  const split = bytes.indexOf(0xe9) + 1;
  const response = new Response(
    new ReadableStream({
      start(controller) {
        controller.enqueue(bytes.slice(0, split));
        controller.enqueue(bytes.slice(split));
        controller.close();
      },
    }),
    { headers: { "Content-Type": "text/event-stream" } },
  );
  assert.deepEqual(await readDraftSSE(response), { text: "题" });
});

test("accepts ordinary JSON success and preserves JSON error status", async () => {
  assert.deepEqual(await readDraftSSE(Response.json({ text: "ok" })), { text: "ok" });
  await assert.rejects(
    readDraftSSE(Response.json({ error: "denied" }, { status: 403 })),
    (error) => error.status === 403 && error.message === "denied",
  );
});

test("throws with the HTTP status returned in a result event", async () => {
  const response = responseFrom(['event: result\ndata: {"status":409,"body":{"error":"revision conflict"}}\n\n']);
  await assert.rejects(
    readDraftSSE(response),
    (error) => error.status === 409 && /revision conflict/.test(error.message),
  );
});

test("does not treat an empty stream as success", async () => {
  await assert.rejects(readDraftSSE(responseFrom([])), /empty/i);
});

test("rejects a truncated result frame", async () => {
  await assert.rejects(
    readDraftSSE(responseFrom(['event: result\ndata: {"status":200,"body":{"text":"partial"}}'])),
    /empty|incomplete/i,
  );
});

test("preserves reader errors", async () => {
  const stream = new ReadableStream({
    start(controller) {
      controller.error(new Error("connection reset"));
    },
  });
  await assert.rejects(readDraftSSE(new Response(stream)), /connection reset/);
});
