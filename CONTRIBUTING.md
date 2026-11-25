# Contributing to Lanvoy

## Development

Building Lanvoy needs Go 1.27.4 or later and Node.js 26, the version in `.nvmrc`. The tests also need Docker, which runs their PostgreSQL. The Makefile runs the common tasks:

| Command             | Purpose                                                                  |
| ------------------- | ------------------------------------------------------------------------ |
| `make fmt`          | Formats the Go code and the interface                                    |
| `make lint`         | Verifies formatting, lints, checks types and finds known vulnerabilities |
| `make test`         | Runs the tests                                                           |
| `make build`        | Builds the interface and `bin/lanvoy`                                    |
| `make check`        | Does what GitHub Actions verifies on each pull request                   |
| `make db-up`        | Starts PostgreSQL for development and the tests, with its data in memory |
| `make db-down`      | Stops PostgreSQL and discards its data                                   |
| `make create-admin` | Creates the first admin in the development database                      |

golangci-lint and govulncheck are pinned in `tools/go.mod`, the interface's tools in `web/package-lock.json`.

Until the TPM is supported, builds carry the `dev` tag and read their data key from a file: `make db-up` creates one in `.dev/`, outside git. A build without the tag cannot read secrets.

The command line takes its settings from the environment:

| Variable                        | Holds                                                |
| ------------------------------- | ---------------------------------------------------- |
| `LANVOY_DATABASE_URL`           | The database URL of the core's own role, `lanvoy`    |
| `LANVOY_MIGRATION_DATABASE_URL` | The database URL that migrations use, as a superuser |
| `LANVOY_DEV_KEY_FILE`           | The data key file of a development build             |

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
