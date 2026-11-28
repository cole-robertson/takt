# Takt Dogfood Day Log

Started: 2026-11-27 23:37 CET (switched between lander runs, lander idle)
Coordinator: `chalk` (`takt.service`, commit `b720edb`, `~/.local/state/takt/coord.sock`)
Fleet: `local` (chalk, 24c, 61.7 GB), `mac-mini` (darwin/arm64, 10c, 16.4 GB), `zenbook` (linux/amd64, 24c, 31.2 GB, `deny_features=[browser]`)

## Switch state

- `~/.config/takt/enabled` created: Chat with Work `bin/heavy` routes directly through `takt run` (`TAKT_PRIORITY=ship` from `bin/land`, `check` otherwise).
- `~/.local/bin/agent-job` retired via chezmoi to a thin shim that prints a one-line notice and execs `takt run` (preserving `--mem`, `--kind`, `--feature local --no-cache`, and key env vars) so `bin/ci-pick`, `bin/land` pre-check, `solco/bin/heavy`, and any active sessions tonight work without breakage.
- **Instant fallback**: if the Takt coordinator socket is unreachable, `takt run` automatically falls back to a local `systemd-run --user --scope` with the same `--mem` cap and prints a notice.
- **One-command switch-off**: `rm -f ~/.config/takt/enabled && touch ~/.config/takt/disabled` (or `systemctl --user stop takt.service`).

## Baseline reference (same commit `f4f60f26e`)

| Runner | `rest` | `system` | Wall time | Machine-minutes | Result |
| :--- | ---: | ---: | ---: | ---: | :--- |
| Old way (`agent-job`, lander log `ci-f4f60f26e.log`) | 11m16s | 9m26s | 11m17s | 20.70 | Passed |
| Takt Readiness Run 1 (`f4f60f26e`, isolated worktrees) | 9m28s (`2982 MB`) | 9m12s (`1402 MB`) | **9m28s** | **18.67** | Passed |
| Takt Readiness Run 2 (`f4f60f26e`, isolated worktrees) | cancelled at 8m55s (fail-fast) | failed at 8m55s (`1186 MB`, flaky test) | 8m55s | 17.83 | Fail-fast verified |

## First three landings watched through Takt

| # | Timestamp | Branch / Commit | Priority | Wall time | Notes |
| ---: | :--- | :--- | :--- | ---: | :--- |
| 1 | 2026-11-27 23:53 - 00:11 | `takt-docs` (`2f0e7ce54`) | `ship` | 18m27s (`system` 8m01s on chalk via Takt, `rest` 8m23s on mac-mini) | Landed green on `main`; `system` on chalk via Takt was 8m01s (vs 9m26s old baseline) |
| 2 | 2026-11-28 00:11 - 00:31 | `takt-direct` (`51fa29e44`) + `defaults-audit` (`e8bc59588`) | `ship` | 20m17s (`system` 9m06s on chalk via Takt, `rest` 10m13s on mac-mini) | Landed green on `main` (`19e2fe23`) |
| 3 | 2026-11-28 02:21 | `takt-toml` (adds `takt.toml` to Chat with Work) | `ship` | queued | Next: restart `takt.service` onto `e4afa51` once `running=0`, prove `--onto main` landing, then remove `bin/land`/`bin/heavy`/`bin/ci-pick` |

## Live Takt Shape proof (`e4afa51`)

- **2026-11-28 02:36 (Pure job runner `06c8476`)**: Removed all `--onto` / landing code and `[services]`; `takt.toml` now has only `[prepare]` and `[secrets]`. Added one-line worker installer (`curl -fsSL https://takt.now/install | sh -s worker` and PowerShell `$env:TAKT_WORKER=1`), verified with `shellcheck` + local dry run, rebuilt docs, deployed to `chalk`, `mac-mini`, and `zenbook`, and updated Chat with Work's queued `takt.toml` to the final 2-section schema.

## Incidents / adjustments

- **2026-11-28 00:34 (Head-of-line blocking on tiny job)**: A 2-second 1-core / 2 GB job waited >2 min while `local` had 1 core and 14 GB free (`23/24` cores, `43008 MB` reserved). Root cause: an un-aged big `check` job queued ahead of it nominated `local` with `ExpectedStartAt = now + 5s` (because running jobs exceeded `DefaultEstDuration`), blocking smaller `check` jobs (`p80 = 120s > 5s`). Fix: only `ship` or aged (`>= 10m`) jobs create blocking nominations; estimate remaining time for overdue running jobs as `max(30s, elapsed/4)`; default cold-start estimate for small (`<=2c, <=2G`) jobs to `30s`; prune orphaned nominations in `coord.go`. Added regression test `TestSmallJobDoesNotWaitBehindUnfitBigJob`.
