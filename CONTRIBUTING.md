# Contributing to Lanvoy

## Development

Building Lanvoy needs Go 1.27.4 or later and Node.js 26, the version in `.nvmrc`. The tests also need Docker, which runs their PostgreSQL. The Makefile runs the common tasks:

| Command        | Purpose                                                                  |
| -------------- | ------------------------------------------------------------------------ |
| `make fmt`     | Formats the Go code and the interface                                    |
| `make lint`    | Verifies formatting, lints, checks types and finds known vulnerabilities |
| `make test`    | Runs the tests                                                           |
| `make build`   | Builds the interface and `bin/lanvoy`                                    |
| `make check`   | Does what GitHub Actions verifies on each pull request                   |
| `make db-up`   | Starts PostgreSQL for development and the tests, with its data in memory |
| `make db-down` | Stops PostgreSQL and discards its data                                   |

golangci-lint and govulncheck are pinned in `tools/go.mod`, the interface's tools in `web/package-lock.json`.

## Branches

`main` is the only long-lived branch. Every change is made on its own branch, named `<type>/<topic>`, for example `docs/readme`.

## Commits

Commits follow [Conventional Commits](https://www.conventionalcommits.org/):

```
docs: add the README
```

- **Types:** `feat`, `fix`, `docs`, `refactor`, `test`, `build`, `ci`, `chore`.
- **Subject:** imperative, at most 72 characters, no period.
- **Body**, when needed: why the change was made, not what changed, wrapped at 72 characters.

## Pull requests

- One topic per pull request, kept small.
- **Title:** the same format as a commit subject.
- **Description:** **What**, in one to three bullets, and **Why**, in one short paragraph. Changes to code add **How it was checked**.
- Pull requests are squash-merged, so each becomes one commit on `main`. The branch is deleted after merging.
- Every pull request is reviewed and merged by the maintainer.

## Authorship

Commits and pull requests are attributed to people only. No tool or assistant is named as an author or co-author.

## Language

Everything in this repository is written in American English. Product names keep their own spelling.
