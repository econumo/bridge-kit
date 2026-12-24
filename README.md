# Econumo bridge kit

What you need to write a bridge. Bridges connect [Econumo](https://github.com/econumo/econumo), a self-hosted budgeting app, to banks.
A bridge is a small web server that you run next to Econumo. The protocol is described in Econumo's
guide, `docs/econumo-bridges.md`. Each bridge is a repository of its own, such as
[econumo/bridge-simplefin](https://github.com/econumo/bridge-simplefin).

**Work in progress.** No released Econumo can use these bridges yet. For a bridge that works today, see
[econumo/bridge-example](https://github.com/econumo/bridge-example).

## Writing a bridge

1. **The bank gives you a token?** Copy one file, in [Go](examples/token-go/main.go) or
   [Python](examples/token-python/bridge.py), of at most 150 lines, and replace the bank in it. You
   need nothing else from here.
2. **The bank sends codes, wants an approval or has its own sign-in page?** Use
   [`core`](core): it does the sessions, the encryption and the limits, and your bank is one
   function. See [writing a provider](docs/writing-a-provider.md).
3. **Another language?** Follow the guide and test your bridge with the [checker](checker).

## What is here

| | |
|---|---|
| [`examples/`](examples) | Whole bridges in one file |
| [`core/`](core) | The Go library |
| [`bridgetest/`](bridgetest) | Plays Econumo in your bridge's tests |
| [`providers/fakebank/`](providers/fakebank) | A bank that does not exist, with every kind of question |
| [`bridges/example/`](bridges/example) | The fake bank as a container, to try out Econumo's side |
| [`checker/`](checker) | Tests any running bridge against the rules |

Licensed under the [AGPL-3.0](LICENSE).
