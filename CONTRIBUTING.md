# Contributing to Cronium

Thank you for helping improve Cronium.

## Development setup

You need Go 1.25 or newer and Docker with Compose.

1. Fork and clone the repository.
2. Create a focused branch from `main`.
3. Run `go test -race ./...` and `go vet ./...`.
4. Build the container with `docker build -t cronium:dev .`.
5. Open a pull request that explains the problem and the proposed change.

Add or update tests for behavior changes. Keep unrelated changes in separate
pull requests. By contributing, you agree that your contributions are licensed
under the Apache License 2.0.
