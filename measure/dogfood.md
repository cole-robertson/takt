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

- **2026-11-28 03:52 (Argv quote-stripping bug on `bash -lc "cd ... && ..."` + missing `--cwd` check)**: Local jobs CAN see `~/.cache` (no sandboxing/ProtectHome/mount namespace). Root cause: `cmd/takt/main.go` joined multi-arg commands with `strings.Join(cmdParts, " ")`, stripping quotes before `os_unix.go` ran `sh -c`. `takt run -- bash -lc "cd ~/.cache/foo && test"` became `sh -c 'bash -lc cd ~/.cache/foo && test'`, so `bash -lc cd` ran bare `cd` (to `$HOME`, exit 0) and then `test` ran in the caller's `$PWD` (main checkout). Audit of last 40 jobs in `takt.db`: `20261128-031926-900a1219` (`cwd=/home/carmine/Work/chatwithwork`, `bash -lc cd ~/.cache/cww-depth && ...`) was affected; other `bash -lc` jobs already had `cwd` set to their worktree (`cww-depth`, `cww-flips`, `cww-flips-main`, `cww-wk-check`). Fix: POSIX-quote every arg when `len(cmdParts) > 1` (`joinCommandArgs`), and refuse immediately on nonexistent `--cwd` in both CLI and worker (`os_unix.go`, `os_windows.go`). Added `TestJoinCommandArgsPreservesBashLC` and `TestExecRefusesMissingWorkDir`.
- **2026-11-28 13:46 (Missing explicit `--env` forwarding in `takt run` / MCP)**: Chat with Work's `bin/land` pre-check did not forward `TEST_DATABASE` / `DEVELOPMENT_DATABASE` into `takt run`, so worktree tests ran against the main checkout's test DB and failed on pending migrations. Fix: added repeatable `--env NAME[=VALUE]` on `takt run` / `takt submit` and `env` on MCP `submit` (plain values only, never forwarding the whole environment, secrets stay in `[secrets]`; included in dedupe/pass-cache key). Added `TestResolveEnvFlags` and `TestEnvForwardingAndDedupeIsolation`. Updated Chat with Work's `bin/land`, `bin/heavy`, and `bin/ci-pick` to forward `TEST_DATABASE` / `DEVELOPMENT_DATABASE` via `--env`.
- **2026-11-28 14:44 (Embedded Takt skill + Claude Code plugin)**: Embedded version-matched `SKILL.md` in the `takt` binary (`takt skill install [--agents claude,codex,cursor,all]` and `takt skill print`), bundled `plugins/claude-code` (`.claude-plugin/plugin.json`, `.mcp.json`, `skills/takt/SKILL.md`), added drift test `TestClaudePluginSkillMatchesEmbedded`, documented Claude Code, Codex, and Cursor setup on the site.
- **2026-11-28 14:46 (Loop harness `evals/loop/`)**: Built self-contained `sample-app` (Go app + `takt.toml` + `bin/test`, `bin/test-browser` with headless Chromium, `bin/render-video` with FFmpeg, `bin/sign-release` with `[secrets]`), 5 realistic tasks (`tasks.yaml`), `setup-run.sh`, and `score.py` scoring Takt DB + agent transcripts on `used_takt`, `sized_right`, `polling`, `wrong_machine`, `wasted_reruns`, `wall_sec`, `machine_hours`, and `tokens`. Verified end-to-end.
- **2026-11-28 14:48 (Live SSE web dashboard)**: Added embedded zero-build-step dashboard served by `takt serve` on `127.0.0.1:7742` by default (`--web` / `TAKT_WEB_ADDR`, opt-in to share, empty to disable): SSE `/events`, `/api/status`, machine lanes with proportional core/RAM job blocks, queue panel, SVG `--after` chain arrows, fading finished chips, pulsing Beat mark, Space Grotesk + orange brand in light & dark. Added `TestWebDashboardAndSSE` and captured `docs-preview/dashboard-{light,dark}.png`.
- **2026-11-28 14:51 (Loop Round 1 fixes: 1, 3, 4, 6 + coordinator restart)**: Fixed version skew detection (`X-Takt-Version` header, `Coordinator`/`Client` versions in `takt status`, refuse `--env`/snapshot/secrets against older coordinator, added `takt drain`), strict JSON `DisallowUnknownFields` on `/submit` and `/machines`, critical false-green cache bug (never hit pass cache/dedupe without an exact `GitCommit` snapshot, include `GitCommit`/`Env`/`Inputs` in key), and `evals/loop/setup-run.sh` (`git commit --no-gpg-sign -am`, `origin.git` `HEAD -> refs/heads/main`, `concurrent-peers` seed). Restarted `takt.service` onto the new binary.
- **2026-11-28 15:03 (Loop Round 2 fixes: 1, 2, 3, 4)**: Implemented end-to-end `--artifact` collection (`collectArtifacts` in `internal/coord/ship.go` for both local and remote SSH workers via gzipped tar over coordinator SSH into content-addressed `stateDir/blobs/` + submitter `WorkDir`, wired into MCP `submit`, tested with `TestArtifactCollectionCopiesFilesBack`); added atomic `script/deploy-local` (test, build, `takt drain`, install, restart `takt.service`, deploy to `mac-mini` and `zenbook`, verify zero skew); updated `score.py` and `code-and-secrets.md` for local-first placement policy; updated `sample-app/main_test.go` to log `SUITE_ITERATIONS` and take ~2s at `500000`.

## Incidents / adjustments

- **2026-11-28 00:34 (Head-of-line blocking on tiny job)**: A 2-second 1-core / 2 GB job waited >2 min while `local` had 1 core and 14 GB free (`23/24` cores, `43008 MB` reserved). Root cause: an un-aged big `check` job queued ahead of it nominated `local` with `ExpectedStartAt = now + 5s` (because running jobs exceeded `DefaultEstDuration`), blocking smaller `check` jobs (`p80 = 120s > 5s`). Fix: only `ship` or aged (`>= 10m`) jobs create blocking nominations; estimate remaining time for overdue running jobs as `max(30s, elapsed/4)`; default cold-start estimate for small (`<=2c, <=2G`) jobs to `30s`; prune orphaned nominations in `coord.go`. Added regression test `TestSmallJobDoesNotWaitBehindUnfitBigJob`.
