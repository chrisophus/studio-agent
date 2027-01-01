#!/usr/bin/env python3
"""Drive the packed TUI in a real terminal (tmux) against a local Go agent."""
from contextlib import suppress
import json
import os
from pathlib import Path
import re
import selectors
import shlex
import subprocess as sp
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]


def smoke(binary, tmp):
    env = dict(os.environ, STUDIO_AGENT_HOME=str(tmp / "home"),
               STUDIO_AGENT_CONFIG=str(tmp / "config.json"), XDG_CONFIG_HOME=str(tmp / "xdg"),
               PREVIEW_KEY="scripted", STUDIO_AGENT_STATUS="0", TERM="xterm-256color")
    env.pop("TMUX", None)
    env.pop("TMUX_PANE", None)
    panel = "tui:0.0"
    socket = ["tmux", "-S", str(tmp / "tmux.sock")]
    agent = tmp / "studio-agent"
    project = tmp / "project"
    project.mkdir()
    sp.run(["go", "build", "-o", str(tmp) + "/", "./cmd/studio-agent", "./internal/preview"],
           cwd=ROOT, check=True, timeout=120)
    cmd = [str(binary), "-agent", str(agent)]

    def tm(*args):
        return sp.check_output([*socket, *args], env=env, text=True, timeout=5)

    def enter(text):
        tm("send-keys", "-t", panel, "-l", text)
        tm("send-keys", "-t", panel, "Enter")

    def idle(screen):
        # The activity line says only "ready" before a turn; after one it says how long it took.
        return re.search(r"^\s*ready(\s|$)", screen, re.M)

    def wait(label, check):
        end = time.monotonic() + 15
        while True:
            screen = tm("capture-pane", "-p", "-t", panel)
            result = check(screen)
            if result:
                return result
            if time.monotonic() >= end:
                raise AssertionError(f"timed out waiting for {label}:\n{screen}")
            time.sleep(0.1)

    model = sp.Popen([tmp / "preview", "model", "-listen", "127.0.0.1:0"],
                     stdout=sp.DEVNULL, stderr=sp.PIPE, text=True)
    try:
        with selectors.DefaultSelector() as sel:
            sel.register(model.stderr, selectors.EVENT_READ)
            if not sel.select(timeout=10):
                raise RuntimeError("scripted model did not start")
            line = model.stderr.readline()
        url = re.search(r"the model is at (\S+)", line)
        if not url:
            raise RuntimeError(f"scripted model startup: {line}")
        (tmp / "config.json").write_text(json.dumps({
            "mode": "interactive", "main": "strong", "suggest": False, "recap": False,
            "tiers": {"strong": {"api": "anthropic", "base_url": url[1],
                                 "key_env": "PREVIEW_KEY", "model": "claude-opus-5-5"}},
        }))
        tm("-f", "/dev/null", "new-session", "-d", "-x", "100", "-y", "28", "-s", "tui",
           "-c", str(project), "env PS1='smoke> ' sh -i")
        enter(shlex.join(cmd))
        wait("new session", idle)
        prompt = "hello from the packaged terminal"
        enter(prompt)
        wait("scripted reply", lambda s: "Done. That is the whole project" in s and "Worked for" in s)
        tm("send-keys", "-t", panel, "C-q")
        match = wait("detach", lambda s: re.search(r"session: (\d{8}-\d{6}-[0-9a-f]+), still running", s))
        sid = match[1]
        holder = tmp / "home" / "sessions" / sid / "agent.json"
        original = json.loads(holder.read_text())["pid"]
        enter(shlex.join([*cmd, "-resume", sid]))
        wait("resumed transcript", lambda s: prompt in s and "Done. That is the whole project" in s and idle(s))
        assert json.loads(holder.read_text())["pid"] == original, "resume did not join the same agent"
        tm("send-keys", "-t", panel, "C-d")
        wait("stop", lambda s: f"session: {sid} (continue with -resume {sid})" in s)
        end = time.monotonic() + 5
        while holder.exists() and time.monotonic() < end:
            time.sleep(0.1)
        assert not holder.exists(), "the resumed agent did not release the session"
        print(f"Packed TUI opened, detached, rejoined agent {original}, and stopped session {sid}.")
    finally:
        try:
            with suppress(sp.TimeoutExpired):
                sp.run([*socket, "kill-server"], env=env, capture_output=True, timeout=5)
            # Also clean up a kept agent if the test failed after starting it.
            for holder in (tmp / "home" / "sessions").glob("*/agent.json"):
                with suppress(sp.TimeoutExpired):
                    sp.run([agent, "stop", holder.parent.name], env=env, capture_output=True, timeout=35)
        finally:
            model.terminate()
            try:
                model.wait(timeout=5)
            except sp.TimeoutExpired:
                model.kill()
                model.wait()


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: python3 smoke-packed.py path/to/studio-agent-tui")
    with tempfile.TemporaryDirectory(prefix="tui-pty-") as path:
        smoke(Path(sys.argv[1]).resolve(strict=True), Path(path))
