"""A complete bridge for one bank that gives its customers an API token."""

import base64
import hashlib
import hmac
import json
import os
import secrets
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from cryptography.exceptions import InvalidTag
from cryptography.hazmat.primitives.ciphers.aead import AESGCM

SECRET = os.environ.get("BRIDGE_SECRET", "")
KEYS = os.environ.get("BRIDGE_KEY", "").split(",")
SERVICES = [{"id": "examplebank", "name": "Example Bank", "countries": ["IE"], "background": True}]


class Handler(BaseHTTPRequestHandler):
    timeout = 30

    def do_GET(self):
        if self.allowed():
            found = self.path == "/v1/services"
            self.reply(200 if found else 404, {"services": SERVICES} if found else {})

    def do_POST(self):
        if not self.allowed():
            return
        if self.path != "/v1/accounts":
            return self.reply(404, {})
        try:
            size = int(self.headers["Content-Length"])
            if not 0 <= size <= 2 << 20:
                raise ValueError
            request = json.loads(self.rfile.read(size))
            result = answer(request)
        except (KeyError, TypeError, ValueError, AttributeError):
            return self.reply(400, {})
        self.reply(200, result)

    def allowed(self):
        given = self.headers.get("Authorization", "").encode()
        if hmac.compare_digest(given, f"Bearer {SECRET}".encode()):
            return True
        self.close_connection = True
        self.reply(401, {})
        return False

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        """Python logs every request by itself. A bridge must not."""


def answer(request):
    service, connection_id = request["service"], request["connection_id"]
    if service != "examplebank":
        return {"error": "unsupported"}
    token = ((request.get("answers") or {}).get("token") or "").strip()
    typed = token != ""
    if not typed:
        connection = request.get("connection")
        if not connection:
            return ask_token() if request.get("interactive") else {"error": "needs_user"}
        token = unseal(connection, service, connection_id)
        if token is None:
            return {"error": "sign_in_again"}
    try:
        accounts = read_bank(token, request)
    except BadToken:
        return ask_token("wrong_answer") if typed else {"error": "sign_in_again"}
    except OSError:
        return {"error": "try_later"}
    return {"accounts": accounts, "connection": seal(token, service, connection_id)}


def ask_token(error=None):
    return {"ask": {
        "id": secrets.token_hex(16), "error": error,
        "text": "Create a token in Example Bank under Profile, API.",
        "fields": [{"id": "token", "type": "password", "label": "API token"}],
    }}


# The connection is encrypted, and opens only for the same service and user.
def seal(text, service, connection_id):
    nonce = secrets.token_bytes(12)
    sealed = nonce + cipher(KEYS[0]).encrypt(nonce, text.encode(), f"{service}\n{connection_id}".encode())
    return "v1." + base64.urlsafe_b64encode(sealed).decode().rstrip("=")


def unseal(connection, service, connection_id):
    try:
        text = connection.removeprefix("v1.")
        raw = base64.urlsafe_b64decode(text + "=" * (-len(text) % 4))
    except ValueError:
        return None
    for key in KEYS:
        try:
            return cipher(key).decrypt(raw[:12], raw[12:], f"{service}\n{connection_id}".encode()).decode()
        except (InvalidTag, ValueError):
            pass
    return None


def cipher(key):
    return AESGCM(hashlib.sha256(key.encode()).digest())


class BadToken(Exception):
    """The bank refused the token."""


# Everything about your bank goes here. This made-up one knows a single token.
def read_bank(token, request):
    if token != "demo-token":
        raise BadToken
    rows, posted = [], 1772366400
    if not request.get("balances_only") and request["start_date"] <= posted < request["end_date"]:
        rows.append({"id": "t-1", "posted": posted, "amount": "-4.50", "payee": "Corner Coffee"})
    return [{"id": "checking", "name": "Checking", "currency": "EUR", "balance": "1520.37", "transactions": rows}]


if __name__ == "__main__":
    if len(SECRET) < 32 or any(len(key) < 32 or key == SECRET for key in KEYS):
        sys.exit("BRIDGE_SECRET and BRIDGE_KEY need at least 32 characters each and must differ")
    ThreadingHTTPServer(("", int(os.environ.get("PORT") or 8192)), Handler).serve_forever()
