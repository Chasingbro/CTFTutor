export class DraftSSEError extends Error {
  status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = "DraftSSEError";
    this.status = status;
  }
}

export async function readDraftSSE<T>(response: Response): Promise<T> {
  if (!response.headers.get("content-type")?.includes("text/event-stream")) {
    const body = await response.json();
    if (!response.ok) throw new DraftSSEError(response.status, body.error ?? `请求失败(${response.status})`);
    return body as T;
  }

  if (!response.body) throw new Error("SSE response has no body");
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let eventName = "";
  let data: string[] = [];
  let result: T | undefined;
  let receivedResult = false;

  const dispatch = () => {
    if (eventName === "result" && data.length > 0) {
      const envelope = JSON.parse(data.join("\n")) as { status?: unknown; body?: T & { error?: string } };
      if (typeof envelope.status !== "number" || !envelope.body) {
        throw new Error("Invalid SSE result event");
      }
      if (envelope.status < 200 || envelope.status >= 300) {
        throw new DraftSSEError(envelope.status, envelope.body?.error ?? `请求失败(${envelope.status})`);
      }
      result = envelope.body;
      receivedResult = true;
    }
    eventName = "";
    data = [];
  };

  const processLine = (line: string) => {
    if (line === "") {
      dispatch();
    } else if (line.startsWith(":")) {
      return;
    } else {
      const colon = line.indexOf(":");
      const field = colon < 0 ? line : line.slice(0, colon);
      const value = colon < 0 ? "" : line.slice(colon + 1).replace(/^ /, "");
      if (field === "event") eventName = value;
      else if (field === "data") data.push(value);
    }
  };

  let finished = false;
  try {
    while (!finished) {
      const { done, value } = await reader.read();
      finished = done;
      buffer += decoder.decode(value, { stream: !done });
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const line of lines) processLine(line.endsWith("\r") ? line.slice(0, -1) : line);
    }
  } finally {
    reader.releaseLock();
  }
  if (!receivedResult) throw new Error("SSE response was empty or incomplete");
  return result as T;
}
