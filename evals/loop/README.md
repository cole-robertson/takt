# Takt Agent Loop Harness

Inspired by RubyLLM's kintsugi agent loop: spawn fresh coding agents against a real sample app, score how they use Takt from Takt's own SQLite DB plus their transcript, and fix every stumble between rounds.

## Layout

- `sample-app/`: self-contained Go + HTML + Chromium + FFmpeg sample repository with `takt.toml` (`[prepare]` + `[secrets]`), `bin/test`, `bin/test-browser`, `bin/render-video`, and `bin/sign-release`.
- `tasks.yaml`: five realistic tasks (`run-tests`, `fix-and-land`, `render-video`, `concurrent-land`, `secret-job`).
- `setup-run.sh`: creates a fresh bare `origin.git` + working checkout + `.signing.key` for a task.
- `score.py`: reads `~/.local/state/takt/takt.db` and the agent's transcript (`.jsonl` or `.txt`) and outputs a structured score (`used_takt`, `sized_right`, `polling`, `wrong_machine`, `wasted_reruns`, `wall_sec`, `machine_hours`, `tokens`).

## Running a round

```sh
SINCE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
evals/loop/setup-run.sh fix-and-land /tmp/takt-eval-1
# Start a fresh Claude Code or Codex session inside /tmp/takt-eval-1/work with the prompt from tasks.yaml
python3 evals/loop/score.py \
  --task fix-and-land \
  --since "$SINCE" \
  --transcript /path/to/agent-transcript.jsonl
```
