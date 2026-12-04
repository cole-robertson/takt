#!/bin/sh
# Runs after the package installs or upgrades /usr/bin/takt. Takt set up for
# the whole machine runs its own copy, which this updates to the package's
# build, restarting its services; config stays. Nothing else changes here.
[ -f /etc/takt/system.json ] || exit 0
/usr/bin/takt system update || echo "takt: the whole-machine install wasn't updated; run sudo takt system update" >&2
exit 0
