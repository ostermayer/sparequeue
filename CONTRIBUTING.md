# Contributions

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Scope

Keep changes small. Explain the user-visible problem and add a test that covers it. Use Go 1.27 and the standard library. Keep functions short and files below 300 lines. Write comments that explain why a choice matters. Update the CLI help and guides together.

Use only synthetic examples. Keep local names, paths, credentials, actual findings and private repositories out of patches. Use the [private channel](SECURITY.md) for safety problems.

## Checks

```sh
gofmt -l cmd internal
go vet ./...
SPAREQUEUE_NEED_SANDBOX=1 go test -race ./...
go list -m all
CGO_ENABLED=0 go build -trimpath -o sq ./cmd/sq
```

Formatting should print nothing. The module list should contain only the `github.com/ostermayer/sparequeue` module. Race tests need a native compiler. Integration tests use Git fixtures and the fake model server. Install Bubblewrap on Linux or use the system sandbox on macOS. The environment setting makes a missing sandbox a failure.

## Review

Check how the change behaves after interruption. Retain compatibility with the [watch protocol](docs/watch.md). Keep untrusted output away from terminal controls. State which platforms and sandbox checks you ran. A cross-build checks compilation only.
