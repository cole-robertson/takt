#!/bin/sh
# Runs after the package installs or upgrades /usr/bin/takt. Takt set up for
# the whole machine runs the package's program: this restarts its services
# on the new build and drops the copy an install from before the package
# kept in /usr/local (takt system update); config stays. It prints nothing
# unless someone has to act.
[ -f /etc/takt/system.json ] || exit 0
/usr/bin/takt system update --quiet || echo "takt: Takt's services here still run the build before this one; run: sudo takt system update" >&2
exit 0
