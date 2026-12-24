# AGENTS.md: cluster-providers

Guidance for AI coding agents working in this repo. `CLAUDE.md` imports it.

## Project overview

One contract for making, finding and connecting to Kubernetes clusters. Providers register
in-process, `database/sql`-driver style, and are chosen at run time by name from a backend or a
flag. Built in: `existing`, `kind` and the layered `vcluster`; add-ons (Chaos Mesh, Prometheus,
service stand-ins) install on any provider's cluster; a conformance suite every provider runs
against itself. Module `github.com/blairham/cluster-providers`, Go 1.27. Sessions satisfy
`github.com/blairham/stack-spec`'s `engine.Session`.

**Pre-release.** The repository is set up; the code has not landed yet. Until it does, `doc.go`
is the whole module.

## Quick reference

| | |
| --- | --- |
| `make build` | `go build ./...` |
| `make test` | `go test -race ./...` (no cluster, no docker) |
| `make fmt` / `make vet` / `make tidy` | gofumpt, `go vet`, `go mod tidy` |

## Design decisions

- **Small public surface.** Every tool that runs on a cluster imports this module. It is `v0`
  (breaking changes allowed) until `kind` and at least one other provider pass its conformance
  suite; from `v1` it only ever gains fields.
- **The library never touches the process.** No environment reads, standard streams, `os.Exit`,
  signals, working directory or `$HOME`. Callers pass paths (a kubeconfig included) and values in.
  A child process gets an explicit `Cmd.Env`. Third-party code that reads the environment is
  called with explicit options. `context.Context` is the only way to cancel.
- **No package-level mutable state.** Defaults are functions, never exported `var`s. Registries
  are values a caller creates, not globals.
- **Reading never creates.** `Lookup` and `Describe` never create a cluster, a namespace or a
  secret.
- **Never touch what it did not create.** Ownership is by label; `Delete` removes only what
  carries it. The current kube context is never changed.
- **Typed errors and typed capabilities**, never parsed stderr and never CLI advice.
- **TLS is always verified.** Skip-verify is never a fallback.
- **Heavy dependencies stay out of the main module.** A provider that needs the Helm SDK or a
  cloud SDK is its own Go module in this repository.

## Conventions

- Go, gofumpt, golangci-lint v2 via the pre-commit hook (never by hand); SPDX header on every
  `.go` file. American English, no em dashes in prose.
- No names of other tools, organizations or their services in code, comments, tests or history:
  examples use neutral names (`example.dev`, `web`, `api`).
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`,
  `.yamllint.yml`, `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and
  CodeQL workflows) are rendered by `blairham/.github`'s `make sync REPO=cluster-providers`; never
  hand-edit them. It is listed in `repos.yml` there, so the weekly drift check covers it.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test, Fuzz); its checks
  report as `CI / <job>`.
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z`
  pull request tags and calls `release.yml`, which runs `go-release.yml`. It is a library, so
  nothing is built: the release is the tagged source archive, a signed `checksums.txt` and
  provenance. The first release is `v0.0.0`.
- The repository needs the same settings as the other release-please repos: the
  `RELEASE_APP_CLIENT_ID` variable, the `RELEASE_APP_PRIVATE_KEY` secret, private vulnerability
  reporting, and a `main` ruleset requiring the CI, CodeQL and PR title checks.

## Testing

- `go test -race ./...` needs no cluster and no docker, and never touches the real kubeconfig or
  home directory: files a test reads or writes live under `t.TempDir()`, and `t.Setenv` points
  `HOME` and `KUBECONFIG` at it, so a stray read is caught rather than served.
- Real-cluster tests run in CI only; pull requests run on kind only.
- New functionality comes with tests in the same pull request; a bug fix with the test that would
  have caught it.
