# Contributing

Issues and pull requests are welcome. For a larger change, open an issue first.

```bash
gofmt -l . && go vet ./... && go test -race ./...
```

- Standard library only.
- Tests never open a real app: use the fake in `open_test.go`. Use made-up names and logins.
- A phone must never be able to send a command, path or address. Keep it that way.
- Update `README.md` and `docs/api.md` with the behavior they describe.
