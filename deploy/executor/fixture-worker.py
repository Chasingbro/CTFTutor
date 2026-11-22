"""Deterministic stdio-only JSONL fixture; platform owns flag adjudication."""

import json
import re
import sys
import threading


MAX_LINE_BYTES = 64 * 1024
MAX_TOTAL_BYTES = 2 * 1024 * 1024
ALLOWED_TOOLS = frozenset(("get_task_brief", "submit_flag"))


def reject_constant(_value):
    raise ValueError("invalid JSON constant")


def parse_json(text):
    return json.loads(text, parse_constant=reject_constant)


def send(frame):
    sys.stdout.buffer.write((json.dumps(frame, ensure_ascii=True) + "\n").encode("utf-8"))
    sys.stdout.buffer.flush()


def assistant(text):
    send({"type": "event", "stream": "stdout", "text": json.dumps({
        "type": "assistant", "message": {"role": "assistant", "content": [
            {"type": "text", "text": text},
        ]},
    })})


def call(identifier, name, arguments):
    if name not in ALLOWED_TOOLS:
        raise ValueError("invalid tool")
    send({"type": "mcp", "id": identifier, "method": "tools/call",
          "params": {"name": name, "arguments": arguments}})


def task_brief(response):
    if not isinstance(response, dict):
        raise ValueError("invalid brief")
    if "content" in response:
        response = parse_json(response["content"][0]["text"])
    if not isinstance(response, dict):
        raise ValueError("invalid brief")
    return response


def run():
    state = "start"
    total = 0
    while True:
        line = sys.stdin.buffer.readline(MAX_LINE_BYTES + 1)
        if not line:
            if state == "waiting":
                # Closing stdin is not cancellation; the parent owns process lifetime.
                threading.Event().wait()
            raise ValueError("incomplete fixture exchange")
        total += len(line)
        if len(line) > MAX_LINE_BYTES or total > MAX_TOTAL_BYTES:
            raise ValueError("input limit")
        frame = parse_json(line.decode("utf-8"))
        if not isinstance(frame, dict):
            raise ValueError("invalid frame")
        if state == "start" and frame.get("type") == "start":
            call(1, "get_task_brief", {})
            state = "brief"
            continue
        expected_id = 1 if state == "brief" else 2
        if (state not in ("brief", "submit")
                or frame.get("type") != "mcp_result"
                or type(frame.get("id")) is not int
                or frame["id"] != expected_id
                or "result" not in frame):
            raise ValueError("unexpected frame")
        if state == "submit":
            # A negative verdict is still a successfully completed exchange.
            return 0
        brief = task_brief(frame["result"])
        notes = str(brief.get("notes") or "")
        if brief.get("wait") or "mode:cancel" in notes:
            assistant("waiting")
            state = "waiting"
            continue
        candidate = brief.get("candidate")
        if candidate is None:
            match = re.search(r"candidate\s*[:=]\s*(\S+)", notes)
            candidate = match.group(1) if match else None
        if not isinstance(candidate, str) or not candidate.strip():
            raise ValueError("missing candidate")
        assistant("Preparing to submit flag for platform verification.")
        call(2, "submit_flag", {"flag": candidate})
        state = "submit"


def main():
    try:
        return run()
    except (ValueError, TypeError, KeyError, IndexError, RecursionError, OSError):
        # Never echo untrusted input, candidate values, or parser diagnostics.
        sys.stderr.write(json.dumps({
            "type": "event", "stream": "stderr", "text": "invalid fixture input",
        }) + "\n")
        return 1


if __name__ == "__main__":
    sys.exit(main())
