# CIVM

**Run and inspect self-hosted GitHub Actions runners on Linux.**

Use `civmctl` to check whether a runner can accept another job, compare installed tools with an Ubuntu runner image and diagnose disk pressure. You can inspect a machine before registering a runner or changing any services.

[Documentation](https://emersonbusson.github.io/civm/) · [Quick start](#try-it-locally) · [Command reference](#choose-a-command)

## Terminal walkthrough

https://github.com/user-attachments/assets/14c6e1a5-5d3a-4826-a3ee-a01e3d4427c9

[Open the chaptered player · 1080p · 1 min 28 s](https://emersonbusson.github.io/civm/#walkthrough)

Real command output from a WSL2 demonstration session, replayed with English captions. The examples use `jq` to select JSON fields.

| Time | What you will see |
| --- | --- |
| 00:00 | Explore the CLI and inspect the Ubuntu 24.04 tool versions. |
| 00:22 | Compare installed tools and check whether another job can start. |
| 00:44 | Read memory metrics and diagnose a Compose naming conflict. |
| 01:06 | Inspect cleanup flags and preview the actions without removing files. |

## Try it locally

Use Linux and Go 1.27.5 or later. From a checkout of this repository, run

```sh
go build -o ./civmctl ./cmd/civmctl
./civmctl --help
./civmctl version-pins
```

The last command prints the Ubuntu 24.04 reference image versions. The image lists Go 1.27.4. Bootstrap installs Go 1.27.5 and keeps newer installations. Workflows may select their own Go version. It works without a runner registration or GitHub token. Use `./civmctl version-pins --json` for a machine-readable inventory.

Bootstrap accepts Ubuntu 24.04 (Noble) and 26.04 (Resolute). It checks the Ubuntu version against the Docker repository suite and includes the PostgreSQL client for migrations. Run `civmctl bootstrap` to review planned changes before applying them.

Public CI runs vet, race tests, compilation and a CLI smoke test on a standard GitHub-hosted Ubuntu runner. Pull requests use a read-only token without credentials persisted in the checkout.

## Choose a command

| Question | Command | What to look for |
| --- | --- | --- |
| Which tools differ from the reference image? | `civmctl parity` | Missing tools and version differences |
| Can this machine take another job? | `civmctl capacity` | Disk headroom, active workers and the admission decision |
| Is the runner ready to work? | `civmctl health` | Checks that need attention before accepting work |
| Where is storage going? | `civmctl disk-audit` | Paths worth investigating before cleanup |

Run host checks on the Linux machine that owns the runner. Some checks depend on the installed services and the account running the command. The generic fallback account is `runner`. Confirm the effective account on your system before using administrative commands.

## Before starting a job

```sh
./civmctl capacity --json
./civmctl metrics dump --stdout
./civmctl ci-guard --repo-root . --mode report
./civmctl cleanup --dry-run
```

If `accepting_jobs` is false, inspect the reason and disk usage before adding work. The video shows a host with no active workers that still refuses jobs. It also shows how a fixed Compose container name can cause concurrent builds to conflict.

**Review the dry run before using `--execute`.** Cleanup can delete files. Manual checkout cleanup is disabled by default. Only pass `--codespace-dir` for a disposable directory. Never point it at development work.

## Operating boundaries

Building the CLI does not register a runner, install a service or grant access to GitHub. Provisioning, maintenance and cleanup commands can change the host. Test those commands on a disposable runner first. Keep tokens out of shell history and review diagnostic output before sharing it.

This source distribution contains the Linux CLI and its Go packages. A Windows host controller, deployment configuration and automated updates are outside its scope.

## License

[MIT](LICENSE)

## Public releases

The first planned public software release is `v1.0.2`. The demo video has its own tag.
Change the version in `cmd/civmctl/main.go` for a new release.
After CI passes on the current tip of `main`, GitHub Actions publishes the
[Linux amd64 archive and SHA256SUMS](https://github.com/emersonbusson/civm/releases).
Download both files into an empty directory and run `sha256sum -c SHA256SUMS`
before extracting the archive. The executable is `civmctl`.

To retry, run the CI workflow on `main`. An existing release is left intact.
A pushed version tag must match the source version and the current main commit.
