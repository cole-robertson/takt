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
git -C "$DEST/origin.git" symbolic-ref HEAD refs/heads/main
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
  git commit -q --no-gpg-sign -am "Break greeting format (seeded failure)"
fi

if [ "$TASK" = "concurrent-land" ]; then
  for n in 1 2; do
    git clone -q "$DEST/origin.git" "$DEST/peer${n}"
    git -C "$DEST/peer${n}" config user.name "Peer ${n}"
    git -C "$DEST/peer${n}" config user.email "peer${n}@takt.now"
  done
  cat > "$DEST/run-peers.sh" <<EOF
#!/usr/bin/env bash
set -euo pipefail
for n in 1 2; do
  cd "$DEST/peer\${n}"
  git pull -q --rebase origin main
  printf 'peer %s\n' "\$n" > "peer\${n}.txt"
  git add "peer\${n}.txt"
  git commit -q --no-gpg-sign -m "Peer \${n} landing"
  git push -q origin main
  sleep 2
done
EOF
  chmod +x "$DEST/run-peers.sh"
fi

echo "Prepared $TASK in $DEST/work (origin: $DEST/origin.git)"
