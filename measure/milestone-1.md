# Takt Milestone 1: Measurement and Readiness

Date: 2026-11-27
Coordinator: `workstation` (`takt.service`, systemd user unit, `~/.local/state/takt/coord.sock`)
Fleet added via `~/.ssh/takt_ed25519`:
- `local` (`workstation`, `linux/amd64`, 24 cores, 61,670 MB RAM, features: `linux,amd64,docker,cuda,go,kvm,nvenc,ruby,node`)
- `build-mac` (`build-mac.local`, `darwin/arm64`, 10 cores, 16,384 MB RAM, features: `darwin,arm64,xcode,ios-simulator,go,ruby,node`)
- `laptop` (`laptop.local`, `linux/amd64`, 24 cores, 31,180 MB RAM, constraints: `deny_features=[browser]`, features: `linux,amd64,go,node,ruby,kvm`)
- `macbook-air` (`macbook-air.local`): asleep during setup (skipped cleanly)

## Files changed per host

- `workstation`: `~/.local/bin/takt`, `~/.ssh/takt_ed25519`, `~/.ssh/takt_ed25519.pub`, `~/.config/systemd/user/takt.service`, `~/.config/systemd/user/takt-jobs.slice`, `~/.agents/skills/takt/SKILL.md`, `~/.local/state/takt/`
- `build-mac.local`: `~/.ssh/authorized_keys` (appended `takt_ed25519.pub`), `~/.local/bin/takt` (`darwin/arm64` static binary)
- `laptop.local`: `~/.ssh/authorized_keys` (appended `takt_ed25519.pub`), `~/.local/bin/takt` (`linux/amd64` static binary)

## Synthetic fleet checks

| Check | Result | Time | Notes |
| :--- | :--- | ---: | :--- |
| Feature routing (`--feature darwin`) | Passed on `build-mac` | 0.9s | Ran `hostname && uname -sm` over dedicated SSH key |
| Feature routing (`--feature cuda`) | Passed on `local` | 0.0s | Ran on `workstation` after adding features to dedupe key |
| Short-TTL pass cache | Hit (`cached`) | 0.0s | Reused `build-mac` pass without re-running |
| Cross-machine group fail-fast | Passed | 1.1s | Failure on `laptop` immediately cancelled 30s sibling on `local` |
| Two-machine unit + E2E suite (`go test ./...`) | Passed (7/7) | 1.1s | Covers placement, constraints, cooldown, preemption, p80 backfill, dedupe, fail-fast, infra retry |

## Real Chat with Work test halves at `check` priority

Tested clean `origin/main` (`5856cf125`) from separate worktree `/home/dev/.cache/cww-land-precheck` with dedicated databases (`chatwithwork_test_takt_rest` and `chatwithwork_test_takt_system`), workstation 1-minute load `4.47`, lander idle:

- `cww-system` (`20261127-215807-ac78e99d`): 8 cores / 8 GB cap on `local`, ran all 1,072 system tests (13,940 assertions) in **9m12s** (552.2s), peak RAM `1,163 MB`. Hit 1 error in a known flaky test (`test/system/reply_before_streams_connect_test.rb:33`, which failed 12 times in the 9-day baseline).
- `cww-rest` (`20261127-215807-edefd64b`): 8 cores / 8 GB cap on `local`, ran in parallel in shared group `cww-5856cf125` with `--fail-fast`. The moment `cww-system` failed at `552.2s`, Takt immediately cancelled `cww-rest` (`fail-fast: sibling 20261127-215807-ac78e99d failed`), saving the remaining ~1.5 minutes of `rest` + seeds and recording `0.15h` wasted machine-hours under `fail_fast`.

## Comparison against baseline (`2026-11-19` to `2026-11-27`)

| Metric | Baseline (9 days) | Takt Milestone 1 |
| :--- | :--- | :--- |
| Split `system` half duration on workstation | 8m20s to 13m21s | 9m12s (inside 8 GB systemd scope) |
| Sibling cancellation on failure | Handled only inside `bin/ci-pick` | Automatic across machines via `group_id` + `fail_fast` |
| Duplicate / repeated check | Re-runs full command | 0.0s pass cache / in-flight dedupe |
| Wrong-machine browser timeouts | 22 `condition was not met` runs | Blocked by `deny_features=[browser]` on `laptop` |
| Priority between lander and agents | None (load average < 12 race) | Strict `ship` > `check` with reservations + `MemAvailable`/PSI floor |

## Readiness decision: READY (for workstation heavy-job scheduling with instant fallback)

- **Ready:** Local heavy jobs (`bin/heavy`, wrapping `bin/ci`, full `bin/rails test`, and `bin/land`'s CI runs) can safely route through Takt behind an instant opt-in flag (`TAKT_ENABLED=1` or `~/.config/takt/enabled`), with `bin/land` setting `TAKT_PRIORITY=ship` and agent runs defaulting to `check`. If Takt is stopped or the flag is removed, `bin/heavy` falls back transparently to `agent-job`.
- **Not yet replaced:** `bin/ci-pick`'s remote Mac execution (git push + screenshot rsync + Linux-only test follow-up) stays intact until Takt gains artifact sync in v1.1.
