<!-- The title becomes the commit: fix: …, feat: …, docs: …, ci: …, chore: … -->

## What and why

## How it was checked

- [ ] tests written first and passing (`go test -race ./...` with the test database)
- [ ] no real account data, keys or hostnames in code, fixtures or this text
- [ ] `normalise.Version` raised if a mapping changed
