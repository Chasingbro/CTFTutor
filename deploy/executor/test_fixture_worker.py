import json
from pathlib import Path
import queue
import subprocess
import sys
import threading
import unittest


SCRIPT = Path(__file__).with_name("fixture-worker.py")


def wire(frame):
    return json.dumps(frame, ensure_ascii=False).encode("utf-8") + b"\n"


def start():
    return {"type": "start"}


def result(identifier, value):
    return {"type": "mcp_result", "id": identifier, "result": value}


class FixtureWorkerTests(unittest.TestCase):
    def run_frames(self, frames):
        return self.run_bytes(b"".join(wire(frame) for frame in frames))

    def run_bytes(self, payload):
        return subprocess.run(
            [sys.executable, "-B", str(SCRIPT)], input=payload,
            capture_output=True, timeout=5,
        )

    def assert_invalid_input(self, completed):
        self.assertEqual(completed.returncode, 1)
        for output in (completed.stdout, completed.stderr):
            for line in output.splitlines():
                try:
                    frame = json.loads(line)
                except ValueError:
                    self.fail("worker output must contain only JSONL frames")
                self.assertIsInstance(frame, dict)
                self.assertIn(frame.get("type"), ("event", "mcp"))
                if frame["type"] == "event":
                    self.assertIn(frame.get("stream"), ("stdout", "stderr"))
                    self.assertIsInstance(frame.get("text"), str)
        self.assertTrue(completed.stderr.endswith(b"\n"))
        self.assertEqual([json.loads(line) for line in completed.stderr.splitlines()], [
            {"type": "event", "stream": "stderr", "text": "invalid fixture input"},
        ])

    def assert_rejected(self, frames):
        self.assert_invalid_input(self.run_frames(frames))

    def test_exception_output_is_jsonl_exit_one_without_input_secrets(self):
        secrets = (b"private-input-marker", b"private-candidate-marker", b"private-token-marker")
        sensitive = {
            "input": secrets[0].decode(),
            "candidate": secrets[1].decode(),
            "token": secrets[2].decode(),
        }
        payloads = [
            wire(sensitive).rstrip(b"\n") + b" malformed\n",
            wire({"type": "start", **sensitive}) + wire(result(1, {"candidate": sensitive})),
        ]
        for payload in payloads:
            with self.subTest(payload=payload):
                completed = self.run_bytes(payload)
                for secret in secrets:
                    self.assertNotIn(secret, completed.stdout + completed.stderr)
                self.assert_invalid_input(completed)

    def test_candidates_and_both_verdicts_exit_zero(self):
        for candidate, verdict, wrapped, notes in [
            ("flag{correct}", True, True, False),
            ("flag{wrong}", False, False, False),
            ("flag{notes}", False, True, True),
        ]:
            with self.subTest(candidate=candidate):
                brief = {"notes": "candidate = " + candidate} if notes else {"candidate": candidate}
                response = {"content": [{"text": json.dumps(brief)}]} if wrapped else brief
                completed = self.run_frames([start(), result(1, response), result(2, {"correct": verdict})])
                self.assertEqual(completed.returncode, 0, completed.stderr)
                self.assertEqual(completed.stderr, b"")
                frames = [json.loads(line) for line in completed.stdout.splitlines()]
                self.assertEqual(frames[0], {"type": "mcp", "id": 1, "method": "tools/call", "params": {"name": "get_task_brief", "arguments": {}}})
                self.assertEqual(frames[2], {"type": "mcp", "id": 2, "method": "tools/call", "params": {"name": "submit_flag", "arguments": {"flag": candidate}}})
                self.assertEqual(len(frames), 3)
                event = frames[1]
                self.assertEqual(event["type"], "event")
                self.assertEqual(event["stream"], "stdout")
                assistant = json.loads(event["text"])
                self.assertEqual(assistant["type"], "assistant")
                self.assertEqual(assistant["message"]["role"], "assistant")
                self.assertNotIn(candidate, event["text"])

    def test_wait_and_cancel_are_live_until_external_termination(self):
        for brief in [{"wait": True}, {"notes": "mode:cancel"}]:
            with self.subTest(brief=brief):
                process = subprocess.Popen([sys.executable, "-B", str(SCRIPT)], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                lines = queue.Queue()
                def collect():
                    for line in process.stdout:
                        lines.put(line)
                reader = threading.Thread(target=collect, daemon=True)
                reader.start()
                try:
                    process.stdin.write(wire(start()) + wire(result(1, brief)))
                    process.stdin.flush()
                    self.assertEqual(json.loads(lines.get(timeout=3))["params"]["name"], "get_task_brief")
                    event = json.loads(lines.get(timeout=3))
                    self.assertEqual(json.loads(event["text"])["message"]["content"], [{"type": "text", "text": "waiting"}])
                    process.stdin.close()
                    with self.assertRaises(subprocess.TimeoutExpired):
                        process.wait(timeout=0.15)
                    process.terminate()
                    self.assertNotEqual(process.wait(timeout=3), 0)
                    reader.join(timeout=3)
                    self.assertTrue(lines.empty())
                finally:
                    if process.poll() is None:
                        process.kill()
                        process.wait(timeout=3)
                    if not process.stdin.closed:
                        process.stdin.close()
                    process.stdout.close()
                    process.stderr.close()

    def test_invalid_frames_ids_order_and_briefs(self):
        cases = [
            [], [start()], [None], [[]], [42], [{"type": "shell", "command": "not executed"}],
            [result(1, {})], [start(), start()], [start(), result(2, {})],
            [start(), result(True, {})], [start(), result("1", {})],
            [start(), result(1, {}), result(1, {})],
            [start(), result(1, {"candidate": "x"}), result(1, {})],
            [start(), result(1, {"candidate": "x"}), {"type": "mcp", "params": {"name": "shell"}}],
            [start(), result(1, None)], [start(), result(1, [])],
            [start(), result(1, {"content": []})],
            [start(), result(1, {"content": [{"text": "not json"}]})],
            [start(), result(1, {"content": [{"text": "[]"}]})],
            [start(), result(1, {"candidate": ""})],
            [start(), result(1, {"candidate": 123})],
            [start(), result(1, {"notes": "no candidate"})],
        ]
        for frames in cases:
            with self.subTest(frames=frames):
                self.assert_rejected(frames)

    def test_malformed_and_oversized_input(self):
        for payload in [b"not json\n", b"\xff\n", b"\n", b"[" * 2000 + b"\n", b'{"type":"start","x":NaN}\n', b" " * (65536 + 1) + b"\n", wire(start()) + wire(result(1, {"wait": True})) + (b" " * 65535 + b"\n") * 33]:
            with self.subTest(length=len(payload)):
                completed = self.run_bytes(payload)
                self.assert_invalid_input(completed)

    def test_exact_line_limit_and_candidate_precedence(self):
        first = wire(start()).rstrip(b"\n")
        first += b" " * (65536 - len(first) - 1) + b"\n"
        completed = self.run_bytes(first + wire(result(1, {"candidate": "literal;$(no-shell)", "notes": "candidate: ignored"})) + wire(result(2, {})))
        self.assertEqual(completed.returncode, 0, completed.stderr)
        submission = json.loads(completed.stdout.splitlines()[2])
        self.assertEqual(submission["params"]["arguments"]["flag"], "literal;$(no-shell)")


if __name__ == "__main__":
    unittest.main()
