# Checker

Tests a running bridge against the rules of the
[guide](https://github.com/econumo/econumo/blob/main/docs/econumo-bridges.md#rules), whatever
language it is written in.

```bash
BRIDGE_SECRET=... go run ./checker --url http://localhost:8192 --answers answers.json --log-file bridge.log
```

It prints `PASS`, `FAIL` or `SKIP` with each rule's id, and exits with 1 if a rule failed. It never
prints the secret or an answer.

| Option | |
|---|---|
| `--answers` | What a user would type, by service and field id, as in [answers.example.json](answers.example.json). For a page that returns, `callback_url` is what the bank adds to the address, such as `code=demo`. Without it there is no sign-in |
| `--log-file` | The bridge's log, searched for secrets at the end |
| `--no-sessions` | For a bridge without sessions |
| `--wrong-answers` | Also types five wrong answers. **A real bank may lock the account** |

**With a real bank** it signs in once for each service in the answers file and then syncs up to four
times. Answers in a file work for passwords and tokens. A code from an SMS cannot be known before,
so test such a service against a stand-in for the bank. Keep the file away from git and delete it
afterwards.

**What it cannot see**: G6, G7, S2 and Q4, the constant-time comparison in G1, whether a bridge
starts with a key equal to its secret (C1), what a cancelled session still does at the bank (N7),
the times after which sessions end (N6, N8), the total limit (N8), the limit on codes sent again
(N9), PKCE (Q5), and whether a replaced token comes at once (C4). A green result says that the bridge
speaks the protocol, not that it is safe to run.
