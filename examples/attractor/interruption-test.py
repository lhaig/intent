import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time
from factory.acceptance import provider_answer, test_factory
from factory.repository_acceptance import provider_answer as repository_answer, test_repository_factory

cli = str(Path(sys.argv[1]).resolve())
started = threading.Event()
respond = threading.Event()
rate_limited = threading.Event()

class Provider(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        request = json.loads(raw)
        if self.headers.get("Authorization") != "Bearer local-test":
            self.send_error(400)
            return
        if self.path.startswith("/factory-"):
            prompt = request["messages"][-1]["content"]
            self.reply(200, {"choices": [{"message": {"content": provider_answer(self.path, prompt)}}]})
            return
        if self.path.startswith("/repository-"):
            prompt = request["messages"][-1]["content"]
            self.reply(200, {"choices": [{"message": {"content": repository_answer(self.path, prompt)}}]})
            return
        if self.path == "/workflow":
            prompt = request["messages"][-1]["content"]
            if "Create a hello world Python script" not in prompt:
                self.send_error(400)
                return
            self.reply(200, {"choices": [{"message": {"content": "completion for " + prompt}}]})
            return
        if self.path == "/fan-in":
            prompt = request["messages"][0]["content"]
            if "Choose from the branches" not in prompt or '"id":"zeta"' not in prompt:
                self.send_error(400)
                return
            self.reply(200, {"choices": [{"message": {"content": "zeta"}}]})
            return
        if request != {
            "model": "local-model",
            "messages": [{"role": "user", "content": "Read the test log"}],
            "reasoning_effort": "low",
        }:
            self.send_error(400)
            return
        if self.path == "/retry" and not rate_limited.is_set():
            rate_limited.set()
            self.reply(429, {"error": "rate limited"})
            return
        if self.path == "/auth":
            self.reply(401, {"choices": [{"message": {"content": "not a success"}}]})
            return
        started.set()
        if not respond.wait(timeout=20):
            return
        self.reply(200, {"choices": [{"message": {"content": "triage complete"}}]})

    def reply(self, status, payload):
        body = json.dumps(payload).encode()
        try:
            self.send_response(status)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def log_message(self, *_):
        pass

with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider) as server:
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    env = dict(
        os.environ,
        LLM_API_KEY="local-test",
        LLM_API_MODEL="environment-model",
        LLM_API_URL=f"http://127.0.0.1:{server.server_port}/test",
        NO_PROXY="127.0.0.1",
        no_proxy="127.0.0.1",
    )
    with tempfile.TemporaryDirectory(prefix="intent-attractor-kill-") as temp:
        work = Path(temp)
        dot = work / "pipeline.dot"
        dot.write_text(
            'digraph CI { goal="the test log"; '
            'model_stylesheet="* { llm_model: local-model; llm_provider: local; reasoning_effort: low; }"; '
            'start [shape=Mdiamond]; triage [prompt="Read $goal", max_retries=1, retry_policy=patient, retry_jitter=false]; '
            'done [shape=Msquare]; start -> triage -> done; }',
            encoding="utf-8",
        )
        run_dir = work / "run"
        process = subprocess.Popen([cli, "run", dot, run_dir], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            assert started.wait(timeout=10), "the provider did not receive a request"
            checkpoint = run_dir / "checkpoint.json"
            before = json.loads(checkpoint.read_text())
            assert before["current_node"] == "triage" and before["completed_nodes"] == ["start"], before
            assert (run_dir / "triage" / "prompt.md").read_text() == "Read the test log"
            assert not (run_dir / "triage" / "response.md").exists()
            status = subprocess.run([cli, "status", run_dir], env=env, check=True, capture_output=True, text=True, timeout=5)
            assert status.stdout.strip() == "running at triage"
            competing = subprocess.run([cli, "resume", run_dir], env=env, capture_output=True, text=True, timeout=5)
            assert competing.returncode == 1 and "cannot lock" in competing.stdout, competing
            process.kill()
            process.communicate(timeout=5)
            assert json.loads(checkpoint.read_text()) == before
            respond.set()
            resumed = subprocess.run([cli, "resume", run_dir], env=env, check=True, capture_output=True, text=True, timeout=10)
            assert "stage_started: start" not in resumed.stderr, resumed
            after = json.loads(checkpoint.read_text())
            assert after["completed_nodes"] == ["start", "triage"], after
            assert after["status"] == "success", after
            assert after["retry_counts"] == {"start": 0, "triage": 0}, after
            assert (run_dir / "triage" / "response.md").read_text() == "triage complete"
            assert json.loads((run_dir / "triage" / "status.json").read_text())["outcome"] == "success"
            print("Checkpoint survived a forced stop and resume skipped the completed start stage. Concurrent resume was rejected.")
        finally:
            respond.set()
            if process.poll() is None:
                process.kill()
                process.communicate(timeout=5)

        retry_dir = work / "retry"
        retry_env = dict(env, LLM_API_URL=f"http://127.0.0.1:{server.server_port}/retry")
        process = subprocess.Popen([cli, "run", dot, retry_dir], env=retry_env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            assert rate_limited.wait(timeout=10), "the provider did not send a rate limit"
            checkpoint = retry_dir / "checkpoint.json"
            stop_waiting = time.monotonic() + 1.5
            while time.monotonic() < stop_waiting:
                retrying = json.loads(checkpoint.read_text())
                if retrying.get("current_attempt") == 1:
                    break
                time.sleep(0.01)
            assert retrying["completed_nodes"] == ["start"] and retrying["current_attempt"] == 1, retrying
            assert retrying["retry_at_ms"] > time.time() * 1000, retrying
            assert json.loads((retry_dir / "triage" / "status.json").read_text())["outcome"] == "retry"
            process.kill()
            process.communicate(timeout=5)
            resumed = subprocess.run([cli, "resume", retry_dir], env=retry_env, check=True, capture_output=True, text=True, timeout=10)
            assert "stage_started: start" not in resumed.stderr, resumed
            final = json.loads(checkpoint.read_text())
            assert final["status"] == "success" and final["retry_counts"]["triage"] == 1, final
            assert final["retry_at_ms"] == 0 and final["current_attempt"] == 0, final
            assert json.loads((retry_dir / "triage" / "status.json").read_text())["attempt"] == 2
            print("Resume waited for a persisted backoff and kept the prior attempt count.")
        finally:
            if process.poll() is None:
                process.kill()
                process.communicate(timeout=5)

        auth_dir = work / "auth"
        auth_env = dict(env, LLM_API_URL=f"http://127.0.0.1:{server.server_port}/auth")
        rejected = subprocess.run([cli, "run", dot, auth_dir], env=auth_env, capture_output=True, text=True, timeout=10)
        assert rejected.returncode == 1 and "HTTP 401" in rejected.stdout, rejected
        auth_state = json.loads((auth_dir / "checkpoint.json").read_text())
        assert auth_state["status"] == "failed" and auth_state["retry_counts"]["triage"] == 0, auth_state

        parallel = work / "parallel.dot"
        parallel.write_text(
            'digraph Branches { split [shape=component]; alpha [type=conditional]; '
            'zeta [type=conditional]; join [shape=tripleoctagon, prompt="Choose from the branches"]; '
            'start -> split; split -> alpha -> join; split -> zeta -> join; join -> end; }',
            encoding="utf-8",
        )
        fan_in_dir = work / "fan-in"
        fan_in_env = dict(env, LLM_API_URL=f"http://127.0.0.1:{server.server_port}/fan-in")
        subprocess.run([cli, "run", parallel, fan_in_dir], env=fan_in_env, check=True, capture_output=True, text=True, timeout=10)
        selected = json.loads((fan_in_dir / "checkpoint.json").read_text())
        assert selected["context"]["parallel.fan_in.best_id"] == "zeta", selected
        print("The provider adapter distinguished HTTP authentication failure and selected a fan-in candidate.")

        pipeline = Path(__file__).parent / "fixtures" / "provider-smoke.dot"
        workflow_dir = work / "workflow"
        workflow_env = dict(env, LLM_API_URL=f"http://127.0.0.1:{server.server_port}/workflow")
        subprocess.run([cli, "run", pipeline, workflow_dir], env=workflow_env, check=True, capture_output=True, text=True, timeout=10)
        workflow = json.loads((workflow_dir / "checkpoint.json").read_text())
        assert workflow["status"] == "success" and workflow["node_outcomes"]["implement"] == "success", workflow
        assert workflow["completed_nodes"] == ["start", "plan", "implement", "review"], workflow
        for stage in ["plan", "implement", "review"]:
            directory = workflow_dir / stage
            assert (directory / "prompt.md").is_file()
            assert (directory / "response.md").is_file()
            assert json.loads((directory / "status.json").read_text())["outcome"] == "success"
        print("The plan, implement, and review pipeline completed with all provider artifacts.")
        test_factory(cli, work, env, f"http://127.0.0.1:{server.server_port}")
        test_repository_factory(cli, work, env, f"http://127.0.0.1:{server.server_port}")
    server.shutdown()
