#!/bin/sh
# The rented-worker trial (script/trials rented-worker): a coordinator and a
# worker it reaches only through a reverse SSH tunnel, both fresh Debian VMs
# booted here with QEMU (KVM). This job plays the provider: the wake and
# sleep commands ask it to start and stop the worker, which comes back at a
# new SSH port with new host keys each time, as a recreated cloud VM does.
#
# $1 is the takt program for linux/amd64.
set -u
TAKT_BIN=${1:?takt binary}
ENVNAME=rented-worker
[ -f /.dockerenv ] || [ -f /run/.containerenv ] || { echo "trial: not in a container; refusing" >&2; exit 2; }
W=$(mktemp -d)
rec() { printf 'TRIAL|%s|%s|%s|%s|%s\n' "$ENVNAME" "$1" "$2" 0 "$3"; }
[ -w /dev/kvm ] || { rec vm-accel FAIL "no usable /dev/kvm in this job"; exit 0; }
ssh-keygen -q -t ed25519 -N '' -f "$W/key"
echo 2222 >"$W/burst.port"
port() { case $1 in home) echo 2221 ;; burst) cat "$W/burst.port" ;; esac; }
SSHOPTS="-i $W/key -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o BatchMode=yes"
on() { h=$1; shift; ssh $SSHOPTS -p "$(port "$h")" ann@127.0.0.1 "$*" 2>&1 </dev/null; }
OUT=""
step() {
  name=$1 h=$2; shift 2
  echo "== $name ($h): $*"
  OUT=$(on "$h" "$*"); rc=$?
  printf '%s\n' "$OUT" | sed 's/^/    | /'
  if [ "$rc" -eq 0 ]; then rec "$name" ok ""; else rec "$name" FAIL "exit $rc"; fi
}
expect() { case $OUT in *"$2"*) rec "$1" ok "" ;; *) rec "$1" FAIL "expected '$2'" ;; esac; }
waitfor() { n=$1; shift; while [ "$n" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 1; n=$((n - 1)); done; return 1; }
check() { what=$1 t=$2; shift 2; if waitfor "$t" "$@"; then rec "$what" ok ""; else rec "$what" FAIL "not within ${t}s"; on home 'takt status'; fi; }
# burst EXPR: the coordinator's record of burst, m, satisfies EXPR.
burst() { on home "takt status --json" | python3 -c 'import json, sys
ms = [m for m in json.load(sys.stdin)["machines"] if m["name"] == "burst"]
tunnel = " ".join(r["detail"] for m in ms for r in m.get("readiness") or [] if r["what"] == "SSH tunnel")
asleep = lambda m: not m.get("asleep_since", "0001").startswith("0001")
draining = lambda m: not m.get("draining_since", "0001").startswith("0001")
sys.exit(not (ms and eval(sys.argv[1], {"m": ms[0], "tunnel": tunnel, "asleep": asleep, "draining": draining})))' "$1"; }
gone() { ! burst True && on home true; }

curl -fsSL -o "$W/base.qcow2" https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2 ||
  { rec vm-image FAIL "couldn't download Debian's cloud image"; exit 0; }
cat >"$W/boot" <<EOF
#!/bin/sh
d=$W/\$1
exec qemu-system-x86_64 -machine q35,accel=kvm -cpu max -smp 2 -m 2048 -display none -serial "file:\$d/serial.log" -monitor none \\
  -drive "file=\$d/disk.qcow2,if=virtio" -drive "file=\$d/seed.iso,if=virtio,media=cdrom" \\
  -netdev "user,id=w,hostfwd=tcp:127.0.0.1:\$2-:22" -device virtio-net-pci,netdev=w -daemonize -pidfile "\$d/pid"
EOF
chmod +x "$W/boot"
for h in home burst; do
  d=$W/$h; mkdir "$d"
  qemu-img create -q -f qcow2 -F qcow2 -b "$W/base.qcow2" "$d/disk.qcow2" 10G
  cat >"$d/user-data" <<EOF
#cloud-config
hostname: $h
users:
  - name: ann
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys: ["$(cat "$W/key.pub")"]
EOF
  printf 'instance-id: %s\nlocal-hostname: %s\n' "$h" "$h" >"$d/meta-data"
  genisoimage -quiet -output "$d/seed.iso" -volid cidata -joliet -rock "$d/user-data" "$d/meta-data"
  "$W/boot" "$h" "$(port "$h")"
done
for h in home burst; do
  if waitfor 120 on "$h" true && on "$h" 'cloud-init status --wait' >/dev/null; then rec "vm-$h" ok ""; else
    rec "vm-$h" FAIL "no ssh"; tail -30 "$W/$h/serial.log"; exit 0
  fi
done
scp -q $SSHOPTS -P 2221 "$TAKT_BIN" ann@127.0.0.1:/tmp/takt
scp -q $SSHOPTS -P 2221 "$W/key" ann@127.0.0.1:.ssh/id_ed25519
on home 'sudo install -m 755 /tmp/takt /usr/local/bin/takt'

# The provider: /start answers with the worker's new SSH port, /stop ends it.
# While $W/slow is there a started worker boots only once it is gone.
cat >"$W/provider.py" <<'EOF'
import http.server, os, signal, subprocess, sys, threading, time
w = sys.argv[1]; port = [2222]
def boot(p):
    while os.path.exists(w + "/slow"): time.sleep(0.2)
    subprocess.run([w + "/boot", "burst", str(p)], check=True)
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        verb, name = self.path.strip("/").split("/")
        print(time.strftime("%T"), verb, name, flush=True)
        if name != "burst" or verb == "stop" and os.path.exists(w + "/stop-fails"):
            self.send_response(500); self.end_headers(); return
        out = b"ok"
        if verb == "start":
            port[0] += 1; out = str(port[0]).encode()
            open(w + "/burst.port", "wb").write(out)
            threading.Thread(target=boot, args=(port[0],)).start()
        else:
            subprocess.run(["ssh", *sys.argv[2].split(), "-p", str(port[0]), "ann@127.0.0.1",
                "sudo sh -c 'rm -f /etc/ssh/ssh_host_*; ssh-keygen -A; sync'"], check=False)
            os.kill(int(open(w + "/burst/pid").read()), signal.SIGKILL)
            time.sleep(1)
        self.send_response(200); self.end_headers(); self.wfile.write(out)
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", 9000), H).serve_forever()
EOF
python3 "$W/provider.py" "$W" "$SSHOPTS" >"$W/provider.log" 2>&1 &
PROVIDER=$!

step fleet home 'takt install-wizard --coordinator --yes'
step coordinator-runs-no-jobs home 'takt machine set home --jobs off'
on home "printf 'Host burst\n  HostName 10.0.2.2\n  Port 2222\n  User ann\n  StrictHostKeyChecking accept-new\n' >~/.ssh/config"
step join home 'takt join burst --tunnel --tunnel-port 17743'
check joined 90 burst 'm.get("online")'
cat >"$W/wake" <<'EOF'
#!/bin/sh
set -e
port=$(curl -fsS "http://10.0.2.2:9000/start/$TAKT_MACHINE")
takt machine set "$TAKT_MACHINE" --tunnel "10.0.2.2:$port"
EOF
scp -q $SSHOPTS -P 2221 "$W/wake" ann@127.0.0.1:/tmp/wake
on home 'sudo install -m 755 /tmp/wake /usr/local/bin/rented-wake'
step power-commands home "sudo takt machine set burst --wake-command /usr/local/bin/rented-wake --sleep-command 'curl -fsS http://10.0.2.2:9000/stop/\$TAKT_MACHINE'"

# Asleep, its tunnel is paused, also after the coordinator restarts.
step sleep home 'takt sleep burst'
check paused 10 burst 'asleep(m) and "paused while asleep" in tunnel'
on home 'sudo systemctl restart takt.service'
check paused-after-restart 30 burst 'asleep(m) and "paused while asleep" in tunnel'

# Its wake command finds it at a new address with new host keys, and says so.
step wake home 'takt wake burst'
check tunnel-up 10 burst 'm.get("online") and "paused" not in tunnel and "reconnecting" not in tunnel'
if [ "$(cat "$W/burst.port")" = 2223 ]; then rec new-address ok ""; else rec new-address FAIL "still at $(cat "$W/burst.port")"; fi

# Past its longest time awake it drains, a failed stop leaves it drained,
# and the next stop ends the drain with the sleep.
step max-awake home 'takt machine set burst --max-awake 10m'
touch "$W/stop-fails"
cat >"$W/age.py" <<'EOF'
import glob, sqlite3
db = sqlite3.connect(glob.glob("/var/lib/takt/**/takt.db", recursive=True)[0], timeout=20)
db.execute("UPDATE machines SET data=json_set(data,'$.awake_since','2026-01-01T00:00:00Z') WHERE name='burst'")
db.commit()
EOF
scp -q $SSHOPTS -P 2221 "$W/age.py" ann@127.0.0.1:/tmp/age.py
step awake-for-long home 'sudo python3 /tmp/age.py'
check drains 40 burst 'draining(m) and m.get("sleep_when_drained")'
stops() { [ "$(grep -c 'stop burst' "$W/provider.log")" -ge 2 ]; }
check stop-was-tried 40 stops
sleep 3
check failed-stop-stays-drained 1 burst 'draining(m) and not asleep(m)'
rm "$W/stop-fails"
step sleep-again home 'takt sleep burst'
check drain-ends-asleep 20 burst 'asleep(m) and not draining(m)'

# A wake that fails leaves the way in open for a worker that starts late:
# Takt gives up on this one while the machine isn't even booting yet.
touch "$W/slow"
on home 'timeout 8 takt wake burst'
sleep 5
rm "$W/slow"
check late-start-connects 150 burst 'm.get("online") and not asleep(m)'

# Removed, it is gone, across a restart too.
step remove home 'takt remove burst'
on home 'sudo systemctl restart takt.service'
check removed 30 gone
on home 'sudo journalctl -u takt.service --no-pager | tail -40'
cat "$W/provider.log"
kill $PROVIDER
for h in home burst; do kill "$(cat "$W/$h/pid")" 2>/dev/null; done
exit 0
