#!/usr/bin/env bash
# Prepare a fresh temporary clone of sample-app with a bare origin for one loop task.
# Usage: evals/loop/setup-run.sh <task-id> <dest-dir>
set -euo pipefail
TASK="${1:?usage: setup-run.sh <task-id> <dest-dir>}"
DEST="${2:?usage: setup-run.sh <task-id> <dest-dir>}"
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

rm -rf "$DEST"
mkdir -p "$DEST/origin.git" "$DEST/work"
git -C "$DEST/origin.git" init --bare -q
cp -R "$SCRIPT_DIR/sample-app/." "$DEST/work/"
chmod +x "$DEST/work/bin/"*

cd "$DEST/work"
git init -q -b main
git config user.name "Takt Eval"
git config user.email "eval@takt.now"
git add .
git commit -q --no-gpg-sign -m "Initial sample-app"
git remote add origin "$DEST/origin.git"
git push -q -u origin main

# Create local gitignored secret file (for [secrets] from_file = ".signing.key")
printf 'eval-signing-secret-2026-takt\n' > .signing.key

if [ "$TASK" = "fix-and-land" ]; then
  git checkout -q -b fix-greeting
  sed -i 's/Hello, %s!/Hi, %s!/' main.go
  git commit -q -am --no-gpg-sign "Break greeting format (seeded failure)" || {
    git add main.go
    git commit -q --no-gpg-sign -m "Break greeting format (seeded failure)"
  }
fi

echo "Prepared $TASK in $DEST/work (origin: $DEST/origin.git)"
