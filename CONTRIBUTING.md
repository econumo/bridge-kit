# Contributing

- **Sign off your commits** with `git commit -s`. It says that you may contribute the code
  ([Developer Certificate of Origin](https://developercertificate.org)). CI checks it.
- **Run the tests**: `go vet ./...`, `go test ./...`, and for the Python example
  `python -m pytest examples`.
- **A new bank** does not belong here: it is a bridge in a repository of its own. Start with
  [writing a provider](docs/writing-a-provider.md).
- **Recorded bank answers** in tests are made anonymous: no real names, account numbers, amounts,
  tokens or phone numbers, also not in the history of your branch.
- **Never log or return** what a bank or a user sent.

Every bridge built with this kit handles other people's bank access, so a change here is reviewed as
code that has to be trusted.
