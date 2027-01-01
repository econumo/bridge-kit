"""One list of tests for the token examples in every language, over HTTP."""

import json
import os
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

import pytest

HERE = Path(__file__).parent
SECRET, KEY, NEW_KEY = "s" * 40, "k" * 40, "n" * 40
DAY = 86400
POSTED = 1772366400


@pytest.fixture(scope="session")
def commands(tmp_path_factory):
    binary = tmp_path_factory.mktemp("go") / "bridge"
    subprocess.run(["go", "build", "-o", binary, "."], cwd=HERE / "token-go", check=True)
    return {"go": [str(binary)], "python": [sys.executable, "-B", str(HERE / "token-python" / "bridge.py")]}


class Bridge:
    def __init__(self, command, key, log):
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            self.port = s.getsockname()[1]
        env = os.environ | {"BRIDGE_SECRET": SECRET, "BRIDGE_KEY": key, "PORT": str(self.port)}
        self.process = subprocess.Popen(command, env=env, stdout=log, stderr=log)
        for _ in range(100):
            with socket.socket() as s:
                if s.connect_ex(("127.0.0.1", self.port)) == 0:
                    return
            time.sleep(0.05)
        raise RuntimeError("the bridge did not start")

    def call(self, path="/v1/accounts", body=None, secret=SECRET):
        headers = {"Authorization": f"Bearer {secret}"} if secret else {}
        data = json.dumps(body).encode() if isinstance(body, dict) else body
        request = urllib.request.Request(f"http://127.0.0.1:{self.port}{path}", data=data, headers=headers)
        try:
            with urllib.request.urlopen(request, timeout=10) as r:
                return r.status, json.loads(r.read())
        except urllib.error.HTTPError as e:
            return e.code, None

    def ask(self, **changes):
        body = {"service": "examplebank", "connection_id": "user-1.0", "connection": None, "session": "s1",
                "balances_only": False, "start_date": POSTED - DAY, "end_date": POSTED + DAY, "interactive": True}
        status, answer = self.call(body=body | changes)
        assert status == 200
        return answer

    def connect(self):
        return self.ask(ask="q", answers={"token": "demo-token"})["connection"]


@pytest.fixture(params=["go", "python"])
def start(request, commands, tmp_path):
    running, log = [], open(tmp_path / "log", "w+")

    def run(key=KEY):
        running.append(Bridge(commands[request.param], key, log))
        return running[-1]

    run.command, run.log = commands[request.param], tmp_path / "log"
    yield run
    for bridge in running:
        bridge.process.kill()
        bridge.process.wait()
    log.close()


def test_secret(start):
    bridge = start()
    for secret in (None, "wrong", SECRET + "x"):
        assert bridge.call("/v1/services", secret=secret)[0] == 401
        assert bridge.call(body={}, secret=secret)[0] == 401
    assert bridge.call("/v1/services")[1]["services"][0]["id"] == "examplebank"


@pytest.mark.parametrize("secret,key", [("short", KEY), (SECRET, "short"), (SECRET, KEY + ","), (KEY, KEY), ("", "")])
def test_refuses_weak_settings(start, secret, key):
    env = os.environ | {"BRIDGE_SECRET": secret, "BRIDGE_KEY": key, "PORT": "0"}
    assert subprocess.run(start.command, env=env, timeout=10, capture_output=True).returncode == 1


def test_sign_in(start):
    bridge = start()
    first = bridge.ask()["ask"]
    assert [f["type"] for f in first["fields"]] == ["password"]
    wrong = bridge.ask(ask=first["id"], answers={"token": "nope"})["ask"]
    assert wrong["error"] == "wrong_answer" and wrong["id"] != first["id"]
    assert not bridge.ask(ask=wrong["id"], answers={"token": "  "})["ask"].get("error")
    done = bridge.ask(ask=wrong["id"], answers={"token": " demo-token\n"})
    assert done["accounts"][0]["transactions"][0]["amount"] == "-4.50"
    again = bridge.ask(connection=done["connection"], interactive=False)
    assert again["accounts"] == done["accounts"]


def test_connection_fits_only_its_user_and_service(start):
    bridge = start()
    connection = bridge.connect()
    middle = len(connection) // 2
    changed = connection[:middle] + ("A" if connection[middle] != "A" else "B") + connection[middle + 1:]
    for change in ({"connection_id": "user-2.0"}, {"connection_id": "user-1.1"}, {"connection": changed},
                   {"connection": "v1."}, {"connection": "?"}, {"connection": "v1.\u0431"}):
        assert bridge.ask(**({"connection": connection} | change)) == {"error": "sign_in_again"}
    assert bridge.ask(connection=connection, service="other") == {"error": "unsupported"}


def test_not_interactive(start):
    assert start().ask(interactive=False) == {"error": "needs_user"}


def test_dates(start):
    bridge = start()
    connection = bridge.connect()
    rows = lambda **c: bridge.ask(connection=connection, **c)["accounts"][0]["transactions"]
    assert len(rows(start_date=POSTED, end_date=POSTED + 1)) == 1
    assert rows(start_date=POSTED - DAY, end_date=POSTED) == []
    assert rows(balances_only=True, start_date=None, end_date=None) == []


def test_key_rotation(start):
    old = start(KEY).connect()
    both, new = start(f"{NEW_KEY},{KEY}"), start(NEW_KEY)
    moved = both.ask(connection=old)["connection"]
    assert new.ask(connection=old) == {"error": "sign_in_again"}
    assert "accounts" in new.ask(connection=moved)


def test_unreadable_request(start):
    bridge = start()
    for body in (b"{", b"[]", b"\xff"):
        assert bridge.call(body=body)[0] == 400


def test_log_holds_no_token(start):
    bridge = start()
    connection = bridge.connect()
    log = start.log.read_text()
    assert "demo-token" not in log and connection not in log and SECRET not in log


@pytest.mark.parametrize("file", ["token-go/main.go", "token-python/bridge.py"])
def test_stays_short(file):
    assert len((HERE / file).read_text().splitlines()) <= 150


@pytest.mark.parametrize("connection", ["v1.a", "v1.", "v1.\u00e9", "nonsense", "v1.!!!!"])
def test_text_that_is_no_connection(start, connection):
    assert start().ask(connection=connection) == {"error": "sign_in_again"}
