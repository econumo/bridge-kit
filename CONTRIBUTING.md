# Contributing

- **Sign off your commits** with `git commit -s`. It says that you may contribute the code
  ([Developer Certificate of Origin](https://developercertificate.org)). CI checks it.
- **Run the tests**: `go vet ./...`, `go test ./...`, and for the Python example
  `python -m pytest examples`.
- **A new bank** is a package in `providers/`. Start with
  [writing a provider](docs/writing-a-provider.md).
- **Recorded bank answers** in tests are made anonymous: no real names, account numbers, amounts,
  tokens or phone numbers, also not in the history of your branch.
- **Never log or return** what a bank or a user sent.

A provider handles other people's bank access, so it is reviewed as code that has to be trusted:
which hosts it reaches, what it keeps, and what it asks. Merged does not mean enabled: whoever runs
Econumo decides which bridges to add.
