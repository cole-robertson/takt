#!/bin/sh
# The Linux system-install trial (script/trials linux-system): Takt for the
# whole machine, in a fresh Debian VM with systemd, booted here with QEMU
# (KVM: it fails when the job has no /dev/kvm, unless TAKT_TRIAL_TCG=1
# allows emulation). In the VM, as a person with sudo:
#
#   1. a per-user install (takt setup --user), with a job
#   2. takt setup again, for the whole machine: it moves the per-user
#      install in (same name, same worker key) and runs the services as
#      the account takt
#   3. a --here job runs as the person, a container job as takt
#   4. a reboot: the worker is up before anyone logs in
#   5. the join line, for the whole machine (sudo), and takt remove
#   6. takt uninstall leaves nothing
#   7. the one-line installer's wizard installs for the whole machine by
#      default (sudo once), and its uninstall leaves nothing
#
# $1 is the takt program for linux/amd64.
set -u
TAKT_BIN=${1:?takt binary}
ENVNAME=linux-system
[ -f /.dockerenv ] || [ -f /run/.containerenv ] || { echo "trial: not in a container; refusing" >&2; exit 2; }
W=$(mktemp -d)
PORT=2222

now() { date +%s.%N; }
secs() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.1f", b - a }'; }
rec() { printf 'TRIAL|%s|%s|%s|%s|%s\n' "$ENVNAME" "$1" "$2" "$3" "$4"; }
OUT=""
RC=0
# vm NAME COMMAND: runs COMMAND in the VM as the person, records it.
vm() {
  name=$1; shift
  echo "== $name: $*"
  s=$(now)
  OUT=$(ssh $SSHOPTS ann@127.0.0.1 "$*" 2>&1 </dev/null); RC=$?
  e=$(now)
  printf '%s\n' "$OUT" | sed 's/^/    | /'
  flag=$(printf '%s\n' "$OUT" | grep -iE "warn|error|fail|couldn.t|can.t|cannot|denied|panic" | head -1 | cut -c1-140)
  if [ "$RC" -ne 0 ]; then rec "$name" FAIL "$(secs "$s" "$e")" "exit $RC${flag:+: $flag}"
  elif [ -n "$flag" ]; then rec "$name" WARN "$(secs "$s" "$e")" "$flag"
  else rec "$name" ok "$(secs "$s" "$e")" ""; fi
}
q() { ssh $SSHOPTS ann@127.0.0.1 "$*" 2>/dev/null </dev/null; }
# expect NAME WANT: the last step's output has WANT.
expect() {
  case $OUT in *"$2"*) rec "$1" ok 0 "" ;; *) rec "$1" FAIL 0 "expected '$2'" ;; esac
}
waitfor() { n=$1; shift; while [ "$n" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 2; n=$((n - 2)); done; return 1; }
ssh_up() { q true; }
ssh_down() { ! q true; }

# The VM: Debian's cloud image, a person (ann) with sudo, Docker and git.
echo "== the VM"
curl -fsSL -o "$W/base.qcow2" https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2 ||
  { rec vm-image FAIL 0 "couldn't download Debian's cloud image"; exit 0; }
qemu-img create -q -f qcow2 -F qcow2 -b "$W/base.qcow2" "$W/disk.qcow2" 20G
ssh-keygen -q -t ed25519 -N '' -f "$W/key"
SSHOPTS="-i $W/key -p $PORT -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o BatchMode=yes"
cat >"$W/user-data" <<EOF
#cloud-config
hostname: trialbox
users:
  - name: ann
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys: ["$(cat "$W/key.pub")"]
package_update: true
packages: [curl, git, docker.io, polkitd, acl]
EOF
printf 'instance-id: takt-trial\nlocal-hostname: trialbox\n' >"$W/meta-data"
genisoimage -quiet -output "$W/seed.iso" -volid cidata -joliet -rock "$W/user-data" "$W/meta-data"
accel=kvm
if [ ! -w /dev/kvm ]; then
  # The job asked for kvm (--feature kvm): without the device the VM would
  # run emulated, many times slower, and the trial would mean little about
  # timing. Say so and stop, unless emulation was asked for.
  if [ "${TAKT_TRIAL_TCG:-}" != 1 ]; then
    rec vm-accel FAIL 0 "no usable /dev/kvm in this job ($(ls -l /dev/kvm 2>&1 | tr '\n' ' ')uid $(id -u), groups $(id -G)): the VM would run emulated (TCG); TAKT_TRIAL_TCG=1 allows it"
    exit 0
  fi
  accel=tcg
fi
rec vm-accel ok 0 "$accel"
echo "== booting ($accel)"
qemu-system-x86_64 -machine q35,accel=$accel -cpu max -smp 4 -m 6144 -display none -serial "file:$W/serial.log" -monitor none \
  -drive "file=$W/disk.qcow2,if=virtio" -drive "file=$W/seed.iso,if=virtio,media=cdrom" \
  -netdev "user,id=n,hostfwd=tcp:127.0.0.1:$PORT-:22" -device virtio-net-pci,netdev=n \
  -daemonize -pidfile "$W/qemu.pid"
s=$(now)
if waitfor 900 ssh_up && q 'cloud-init status --wait' >/dev/null; then
  rec vm-up ok "$(secs "$s" "$(now)")" "$accel"
else
  rec vm-up FAIL "$(secs "$s" "$(now)")" "no ssh after 15 minutes ($accel)"
  tail -30 "$W/serial.log"
  kill "$(cat "$W/qemu.pid")"
  exit 0
fi
scp $(echo "$SSHOPTS" | sed 's/-p /-P /') "$TAKT_BIN" ann@127.0.0.1:/tmp/takt >/dev/null

# 1. Per user, as before.
vm install-user 'mkdir -p ~/.local/bin && install -m 755 /tmp/takt ~/.local/bin/takt && ~/.local/bin/takt version'
P='export PATH=$HOME/.local/bin:/usr/local/bin:$PATH;'
# Its cache on a disk of its own, as a person sets it for their session
# (environment.d, which their user manager has too).
vm cache-elsewhere 'sudo mkdir -p /srv/takt-cache && sudo chown "$(id -un)" /srv/takt-cache && mkdir -p ~/.config/environment.d && echo TAKT_CACHE_DIR=/srv/takt-cache >~/.config/environment.d/takt.conf && systemctl --user set-environment TAKT_CACHE_DIR=/srv/takt-cache'
vm setup-user "$P takt setup --user"
waitfor 60 q "$P takt machines | grep -Ev 'offline|off since' | grep -q trialbox"
vm user-job "$P mkdir -p ~/proj && cd ~/proj && takt run --here --name 'per-user job' -- echo per-user-ok"
expect user-job-output per-user-ok
KEY=$(q 'sha256sum ~/.local/state/takt/worker.key | cut -c1-16')
[ -n "$KEY" ] && rec user-worker-key ok 0 "$KEY" || rec user-worker-key FAIL 0 "no worker key"
# A dev server runs (--here, detached) while the machine moves: the move
# waits for it, then stops it to run again under the system install.
vm dev-server "$P cd ~/proj && takt run --detach --here --name 'dev server' -- python3 -m http.server 8999"
DEV=$(printf '%s\n' "$OUT" | awk '$1 ~ /^[0-9]+-[0-9]+-[0-9a-f]+$/ { print $1; exit }')
waitfor 30 q 'curl -fsS -o /dev/null http://127.0.0.1:8999/'

# 2. For the whole machine: takt setup (sudo once) moves the per-user
# install in.
vm setup-system "$P takt setup --wait 5s --running requeue"
expect move-waited-for-the-job "the move waits"
expect move-stops-the-job "they run again once the system install is up"
expect cache-kept-said "stays in /srv/takt-cache"
vm cache-kept 'grep "\"cache\"" /etc/takt/system.json; stat -c "%U %n" /srv/takt-cache; test ! -e /var/cache/takt/registry && echo no-new-cache'
expect cache-kept-in-place '"cache": "/srv/takt-cache"'
expect cache-given-to-takt 'takt /srv/takt-cache'
# The person deploys at once, by name (ACLs, polkit), not only through the
# group their sessions get from their next login.
vm operator-acls 'getfacl -p /var/lib/takt/builds /usr/local/lib/takt /var/lib/takt/state/worker.json 2>/dev/null | grep -E "^(# file|user:$(id -un))"'
expect operator-acl-builds 'user:ann:rwx'
expect operator-acl-config 'user:ann:r--'
vm operator-restarts 'systemctl restart takt-worker.service && systemctl is-active takt-worker.service'
vm services-active 'systemctl is-active takt.service takt-worker.service'
# The coordinator's machine never sleeps: no suspend rule here.
vm coordinator-no-suspend-rule 'sudo test -e /etc/polkit-1/rules.d/50-takt-suspend.rules && echo has-suspend-rule || echo no-suspend-rule'
expect coordinator-no-suspend-rule-none no-suspend-rule
vm worker-account 'ps -o user= -p "$(systemctl show -p MainPID --value takt-worker.service)"'
expect worker-runs-as-takt takt
vm user-units-gone 'systemctl --user list-unit-files "takt*.service" --no-legend | wc -l'
expect user-units-gone-none 0
vm same-worker-key 'sudo sha256sum /var/lib/takt/state/worker.key | cut -c1-16'
expect same-worker-key-kept "$KEY"
vm cli-link 'readlink ~/.local/bin/takt; ls -l /usr/local/bin/takt'
if waitfor 90 q "$P takt machines | grep trialbox | grep -Evq 'offline|off since'"; then rec same-machine-online ok 0 ""; else rec same-machine-online FAIL 0 "trialbox isn't online"; fi
vm machines "$P takt machines"
vm status "$P takt status"

# 3. Jobs: --here as the person, in their checkout; a container job as takt.
vm here-job "$P cd ~/proj && takt run --here --name 'here as the person' -- sh -c 'echo here-user=\$(id -un) here-home=\$HOME'"
expect here-job-as-person "here-user=ann"
# The job's environment reaches it as the person, whatever sudo passes on
# (sudo-rs ignores -E).
vm here-job-env "$P cd ~/proj && takt run --here --env TRIAL_VAR=reached --name 'here env' -- sh -c 'echo trial-var=\$TRIAL_VAR job-id=\${TAKT_JOB_ID:+set}'"
expect here-job-env-reached "trial-var=reached"
expect here-job-id-reached "job-id=set"
# The sudo rule names no requiretty, which sudo-rs (Ubuntu's sudo from
# 26.04) rejects, and sudo-rs takes it: it checks out with visudo-rs and
# lets takt run a command as ann.
vm sudoers-sudo-rs 'sudo grep -q requiretty /etc/sudoers.d/takt && echo has-requiretty || echo no-requiretty; sudo apt-get install -y -qq sudo-rs >/dev/null 2>&1; sudo visudo-rs -cf /etc/sudoers.d/takt; echo "sudo-rs-runs-as=$(sudo -u takt sudo-rs -n -u ann -- id -un)"'
expect sudoers-no-requiretty "no-requiretty"
expect sudoers-sudo-rs-parses "parsed OK"
expect sudoers-sudo-rs-runs "sudo-rs-runs-as=ann"
# A --here job over its cap is stopped whole and retried with more memory,
# where it passes: the worker finds the job's cgroup in the takt account's
# user manager. (tail -n 1 keeps all 300M of zeros, which have no newline.)
vm here-oom-cap "$P cd ~/proj && takt run --here --mem 128M --name 'over its cap' -- sh -c 'head -c 300M /dev/zero | tail -n 1 >/dev/null && echo oom-cap-retry-passed'"
expect here-oom-seen "stopped at its 128M memory cap; retrying with"
expect here-oom-retry-passed "oom-cap-retry-passed"
# The dev server that ran during the move runs again, as ann, once.
if waitfor 90 q 'curl -fsS -o /dev/null http://127.0.0.1:8999/'; then rec dev-server-runs-again ok 0 ""; else rec dev-server-runs-again FAIL 0 "nothing serves 8999 after the move"; fi
vm dev-server-state "$P takt status --json | python3 -c 'import json,sys; f=lambda o: [x for v in (o.values() if isinstance(o,dict) else o if isinstance(o,list) else []) for x in f(v)] + ([o] if isinstance(o,dict) and o.get(\"id\")==sys.argv[1] else []); print(\"state=\"+f(json.load(sys.stdin))[0][\"state\"])' $DEV; ps -o user= -C python3 | sort | uniq -c"
expect dev-server-running 'state=running'
expect dev-server-as-ann ' ann'
# Takt's own lines say how it ran again (a requeue, a broken link), then its end.
q "$P takt logs $DEV | grep -a '^takt: '" | sed 's/^/    | /'
vm dev-server-log "$P takt logs $DEV | tail -8"
vm dev-server-stop "$P takt cancel $DEV"
# A restart of the worker service (a deploy) leaves a --here job running,
# and the coordinator gets its end.
vm restart-job "$P cd ~/proj && takt run --detach --here --name 'across a restart' -- sh -c 'sleep 15; echo survived-the-restart'"
RJ=$(printf '%s\n' "$OUT" | awk '$1 ~ /^[0-9]+-[0-9]+-[0-9a-f]+$/ { print $1; exit }')
sleep 3
vm restart-worker 'sudo systemctl restart takt-worker.service && systemctl is-active takt-worker.service'
vm restart-job-wait "$P takt wait $RJ; takt logs $RJ | tail -3"
expect restart-job-done "$RJ done"
expect restart-job-output "survived-the-restart"
TAKT_UID=$(q 'id -u takt')
vm container-job "$P mkdir -p ~/cproj && cd ~/cproj && git init -q 2>/dev/null; printf 'FROM debian:stable-slim\n' >Dockerfile && git add -A && git -c user.name=t -c user.email=t@example.invalid commit -qm c 2>/dev/null; takt run --name 'container as takt' --timeout 1800 -- sh -c 'echo container-uid=\$(id -u)'"
expect container-job-as-takt "container-uid=$TAKT_UID"
vm self-update-dir 'stat -c "%U %G %a" /usr/local/lib/takt /usr/local/lib/takt/takt'

# 4. A reboot: the worker starts at boot, before anyone logs in.
q 'sudo systemctl reboot' || true
waitfor 120 ssh_down
s=$(now)
if waitfor 900 ssh_up; then rec reboot ok "$(secs "$s" "$(now)")" ""; else rec reboot FAIL 0 "no ssh after the reboot"; fi
vm before-login 'w=$(systemctl show -p ActiveEnterTimestampMonotonic --value takt-worker.service); l=$(loginctl show-session "$XDG_SESSION_ID" -p TimestampMonotonic --value); echo "worker $w login $l"; [ "$w" -gt 0 ] && [ "$w" -lt "$l" ] && echo worker-before-login'
expect worker-up-before-login worker-before-login
if waitfor 120 q "$P takt machines | grep trialbox | grep -Evq 'offline|off since'"; then rec online-after-reboot ok 0 ""; else rec online-after-reboot FAIL 0 "trialbox isn't online after the reboot"; fi
vm job-after-reboot "$P cd ~/proj && takt run --here --name 'after reboot' -- echo after-reboot-ok"
expect job-after-reboot-output after-reboot-ok

# 5. The join line, as another machine would run it: sudo once, the whole
# machine. Here it joins this machine again under a new name. A stable
# coordinator's line installs the takt package, which this trial's build
# isn't: TAKT_RELEASE_URL marks the coordinator as a lab's, whose line
# serves its own build instead.
vm lab-release 'sudo mkdir -p /etc/systemd/system/takt.service.d && printf "[Service]\nEnvironment=TAKT_RELEASE_URL=http://127.0.0.1:9\n" | sudo tee /etc/systemd/system/takt.service.d/trial-release.conf >/dev/null && sudo systemctl daemon-reload && sudo systemctl restart takt.service && systemctl is-active takt.service'
waitfor 60 q "$P takt status >/dev/null 2>&1" || rec lab-release FAIL 0 "the coordinator didn't come back"
vm join-command "$P takt join-command"
line=$(printf '%s\n' "$OUT" | grep -m1 '^ *sh -c ' | sed 's/^ *//')
if [ -n "$line" ]; then
  vm join-line "$P $line --name second"
  if waitfor 90 q "$P takt machines | grep second | grep -Evq 'offline|off since'"; then rec second-online ok 0 ""; else rec second-online FAIL 0 "second isn't online"; fi
  vm remove-second "$P takt remove second"
  sleep 10
  vm worker-stays-stopped 'systemctl show -p ActiveState -p ExecMainStatus takt-worker.service'
  expect worker-exit-removed "ExecMainStatus=78"
else
  rec join-line FAIL 0 "takt join-command printed no sh line"
fi
vm lab-release-off 'sudo rm -rf /etc/systemd/system/takt.service.d && sudo systemctl daemon-reload && sudo systemctl restart takt.service'

# 6. Uninstall: nothing is left.
vm uninstall "$P takt uninstall --remove-account"
vm leftovers 'for p in /etc/takt /var/lib/takt /var/cache/takt /usr/local/lib/takt /usr/local/bin/takt /etc/sudoers.d/takt /etc/polkit-1/rules.d/50-takt.rules /etc/systemd/system/takt.service /etc/systemd/system/takt-worker.service /etc/systemd/system/takt.slice ~/.local/bin/takt; do [ -e "$p" ] || [ -L "$p" ] && echo "left: $p"; done; id takt 2>/dev/null && echo "left: the account"; pgrep -u takt >/dev/null 2>&1 && echo "left: processes of takt"; systemctl list-unit-files "takt*" --no-legend; systemctl list-units "takt*" --no-legend; true'
case $OUT in *left:* | *takt*) rec nothing-left FAIL 0 "$(printf '%s' "$OUT" | tr '\n' ' ' | cut -c1-140)" ;; *) rec nothing-left ok 0 "" ;; esac

# 7. The one-line installer on a machine with nothing of Takt's, as an agent
# runs it (--coordinator --yes): it installs the release archive into
# /usr/local/bin (TAKT_FROM_DIR), and its wizard installs for the whole
# machine, with sudo (passwordless here), and starts a fleet whose
# services run as takt.
mkdir -p "$W/rel" && cp dist/install.sh dist/takt_*_linux_amd64.tar.gz "$W/rel/"
scp -r $(echo "$SSHOPTS" | sed 's/-p /-P /') "$W/rel" ann@127.0.0.1:/tmp/ >/dev/null
# With ufw on (ssh let in first), the coordinator's port opens, and it
# closes again at the uninstall.
vm ufw-on 'sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ufw >/dev/null 2>&1; sudo ufw allow 22/tcp >/dev/null && sudo ufw --force enable && sudo ufw status | grep -q 7743 && echo port-open-before || echo port-closed-before'
expect ufw-port-closed-before "port-closed-before"
vm wizard-install 'TAKT_FROM_DIR=/tmp/rel sh /tmp/rel/install.sh --coordinator --yes'
expect wizard-opens-firewall "TCP 7743 in ufw"
expect wizard-summary "Takt runs for the whole machine from boot, as the account takt"
expect wizard-ready "Takt is ready on trialbox"
# takt is in /usr/local/bin, on the PATH: no note about ~/.local/bin.
case $OUT in *"not on your PATH"*) rec wizard-no-path-note FAIL 0 "a PATH note after a whole-machine install" ;; *) rec wizard-no-path-note ok 0 "" ;; esac
vm ufw-port-open 'sudo ufw status | grep "^7743/tcp "'
expect ufw-port-allowed "ALLOW"
vm wizard-services 'systemctl is-active takt.service takt-worker.service; ps -o user= -p "$(systemctl show -p MainPID --value takt-worker.service)"'
expect wizard-worker-as-takt "takt"
if waitfor 90 q "$P takt status | grep trialbox | grep -Evq 'offline|off since'"; then rec wizard-machine-online ok 0 ""; else rec wizard-machine-online FAIL 0 "trialbox isn't online"; fi
vm wizard-here-job "$P cd ~/proj && takt run --here --name 'after the wizard' -- sh -c 'echo wizard-user=\$(id -un)'"
expect wizard-here-as-person "wizard-user=ann"
# The installer run again, with a later build: it updates the install in
# place (sudo once), the services run the new build, and config stays.
OLD=$(q '/usr/local/lib/takt/takt version')
NEW=$(cd dist/update && ls takt_*_linux_amd64.tar.gz | sed 's/^takt_\(.*\)_linux_amd64\.tar\.gz$/\1/')
scp -r $(echo "$SSHOPTS" | sed 's/-p /-P /') dist/update ann@127.0.0.1:/tmp/ >/dev/null
q 'cp /tmp/rel/install.sh /tmp/update/'
vm update-config-before 'sudo sha256sum /var/lib/takt/state/worker.key /etc/takt/system.json; sudo grep -o "\"token\": *\"[^\"]*\"" /var/lib/takt/state/worker.json | sha256sum'
CONFIG=$OUT
vm wizard-update "TAKT_FROM_DIR=/tmp/update TAKT_VERSION=$NEW sh /tmp/update/install.sh --yes"
expect update-says-restart "This restarts its coordinator and worker"
expect update-says-done "Updated Takt $OLD → $NEW on trialbox. Workers on other machines follow within a minute."
vm update-program 'echo "services run $(/usr/local/lib/takt/takt version)"; takt version; systemctl is-active takt.service takt-worker.service'
expect update-services-run-it "services run $NEW"
vm update-config-after 'sudo sha256sum /var/lib/takt/state/worker.key /etc/takt/system.json; sudo grep -o "\"token\": *\"[^\"]*\"" /var/lib/takt/state/worker.json | sha256sum'
[ "$OUT" = "$CONFIG" ] && rec update-config-kept ok 0 "" || rec update-config-kept FAIL 0 "the worker's key or token, or system.json, changed"
if waitfor 90 q "$P takt status | grep trialbox | grep -Evq 'offline|off since'"; then rec update-machine-online ok 0 ""; else rec update-machine-online FAIL 0 "trialbox isn't online after the update"; fi
vm update-here-job "$P cd ~/proj && takt run --here --name 'after the update' -- echo after-update-ok"
expect update-job-output after-update-ok
vm update-again "TAKT_FROM_DIR=/tmp/update TAKT_VERSION=$NEW sh /tmp/update/install.sh --yes"
expect update-again-nothing "nothing to update"
vm wizard-uninstall "$P takt uninstall --remove-account"
vm wizard-leftovers 'for p in /etc/takt /var/lib/takt /usr/local/lib/takt /etc/systemd/system/takt-worker.service; do [ -e "$p" ] && echo "left: $p"; done; id takt 2>/dev/null && echo "left: the account"; true'
case $OUT in *left:*) rec wizard-nothing-left FAIL 0 "$(printf '%s' "$OUT" | tr '\n' ' ' | cut -c1-140)" ;; *) rec wizard-nothing-left ok 0 "" ;; esac
vm ufw-port-closed 'sudo ufw status | grep -q 7743 && echo port-still-open || echo port-closed; sudo ufw --force disable'
expect ufw-port-closed-at-uninstall "port-closed"

# 8. A worker of another machine's fleet keeps its role: a coordinator runs
# here, in this container (the VM reaches it at 10.0.2.2), the VM joins it
# per user, then moves to the system install: its worker only, never a
# coordinator of its own, and one started by hand refuses.
FLEET=$W/fleet
mkdir -p "$FLEET"
TAKT_STATE_DIR=$FLEET TAKT_LINK_HOSTS=10.0.2.2 "$TAKT_BIN" serve --web '' >"$W/fleet.log" 2>&1 &
FLEET_PID=$!
fleet() { TAKT_STATE_DIR=$FLEET "$TAKT_BIN" "$@"; }
waitfor 30 fleet status
line=$(fleet join-command --host 10.0.2.2 2>/dev/null | grep -m1 '^ *sh -c ' | sed 's/^ *//')
if [ -n "$line" ]; then
  vm joined-per-user "$P $line --user --name joined"
  if waitfor 90 sh -c "TAKT_STATE_DIR=$FLEET $TAKT_BIN status | grep -E '^  joined ' | grep -Evq 'offline|off since'"; then rec joined-online ok 0 ""; else rec joined-online FAIL 0 "joined isn't online in the other fleet"; fi
  # A runtime directory a killed runner left (the dev server's, stopped by
  # the first move), whose pid another process holds now, as after a
  # reboot: the move neither waits for that process nor signals it.
  vm joined-stale-run 'd=$HOME/.cache/takt/jobs/stale-r0; mkdir -p $d; echo "{\"job_id\":\"stale\",\"attempt\":0}" >$d/req.json; setsid sleep 3000 >/dev/null 2>&1 </dev/null & p=$!; echo $p >$d/pid; touch -d "2 hours ago" $d/pid; echo $p'
  BYSTANDER=$(printf '%s\n' "$OUT" | tail -1)
  vm joined-setup "$P takt setup"
  expect joined-says-worker-of "this machine is a worker of https://10.0.2.2:7743"
  # A worker: the plan says, and setup writes, the rule that lets Takt's
  # worker suspend it (this VM has no card to wake it by: no Wake-on-LAN,
  # and no failure either).
  expect joined-plans-suspend-rule "a rule that lets Takt put this machine to sleep"
  vm joined-suspend-rule 'sudo cat /etc/polkit-1/rules.d/50-takt-suspend.rules'
  expect joined-suspend-rule-for-takt 'subject.user == "takt"'
  vm joined-repair-idempotent 'sudo takt system repair; sudo cat /var/lib/takt/state/power.json 2>/dev/null || echo no-power-record'
  expect joined-no-wol-record-in-a-vm no-power-record
  case $OUT in *"job(s) run in"*) rec joined-no-stale-wait FAIL 0 "the move waited for a runner that had ended" ;; *) rec joined-no-stale-wait ok 0 "" ;; esac
  vm joined-bystander "kill -0 $BYSTANDER && echo bystander-alive; kill $BYSTANDER"
  expect joined-bystander-untouched "bystander-alive"
  vm joined-no-coordinator 'systemctl is-active takt-worker.service; test -e /etc/systemd/system/takt.service && echo has-a-coordinator-unit; pgrep -u takt -f "takt serve" >/dev/null && echo a-coordinator-runs; true'
  case $OUT in *has-a-coordinator-unit* | *a-coordinator-runs*) rec joined-stays-a-worker FAIL 0 "a coordinator was installed or runs" ;; *active*) rec joined-stays-a-worker ok 0 "" ;; *) rec joined-stays-a-worker FAIL 0 "the worker service isn't active" ;; esac
  if waitfor 90 sh -c "TAKT_STATE_DIR=$FLEET $TAKT_BIN status | grep -E '^  joined ' | grep -Evq 'offline|off since'"; then rec joined-online-after-move ok 0 ""; else rec joined-online-after-move FAIL 0 "joined isn't back in the other fleet"; fi
  vm joined-serve-refused 'sudo -u takt env HOME=/var/lib/takt /usr/local/lib/takt/takt serve --web "" --link "127.0.0.1:7799"; echo exit=$?'
  expect joined-serve-says-why "belongs to the fleet of https://10.0.2.2:7743"
  expect joined-serve-exit "exit=78"
  vm joined-uninstall "$P takt uninstall --remove-account"
  expect joined-uninstall-says-rule "removed /etc/polkit-1/rules.d/50-takt-suspend.rules"
  vm joined-suspend-rule-gone 'sudo test -e /etc/polkit-1/rules.d/50-takt-suspend.rules && echo suspend-rule-left || echo suspend-rule-gone'
  expect joined-suspend-rule-removed suspend-rule-gone
else
  rec joined-per-user FAIL 0 "the other fleet printed no join line"
fi
kill "$FLEET_PID" 2>/dev/null

kill "$(cat "$W/qemu.pid")" 2>/dev/null
exit 0
