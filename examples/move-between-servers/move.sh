#!/bin/bash
# move.sh: an agent's workspace moves to another server mid-task.
#
# Server A runs an agent (agent.py) that keeps its work in memory. A full save
# goes to object storage, server A is lost (engine killed, data folder wiped),
# and server B, starting from an empty data folder, resumes the workspace from
# the bucket: same workspace ID, same process, memory intact.
#
# Run it from any machine that can reach both servers over SSH:
#
#   A=root@server-a B=root@server-b \
#   STORE='s3://my-bucket/cairn?endpoint=https://s3.example.com&region=us-east-1' \
#   AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=... ./move.sh
#
# Both servers: Linux with gVisor (deploy/host-setup.sh) and cairnd, cairn and
# cairn-init from a release's linux archive in BIN. Commands run as root.
#
# A, B          SSH destinations (or SSH_A, SSH_B: whole commands that run
#               stdin as a script, e.g. SSH_A='limactl shell cairn-a sudo bash -s')
# STORE         the --save-store both engines use
# BIN           where the binaries are on the servers (default /usr/local/bin)
# TEMPLATE_TAR  a root filesystem tar on server A to use as the template
#               (default: pull TEMPLATE_IMAGE, python:3.12-slim)
#
# The engines run on 127.0.0.1:7600 with their data in /var/lib/cairn-move-demo,
# which server A's "loss" deletes. Nothing else on the servers is touched.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
: "${STORE:?set STORE to an s3:// save store both servers can reach}"
: "${AWS_ACCESS_KEY_ID:?}" "${AWS_SECRET_ACCESS_KEY:?}"
SSH_A=${SSH_A:-ssh ${A:?set A or SSH_A} sudo bash -s}
SSH_B=${SSH_B:-ssh ${B:?set B or SSH_B} sudo bash -s}
BIN=${BIN:-/usr/local/bin}
TEMPLATE_IMAGE=${TEMPLATE_IMAGE:-python:3.12-slim}
TEMPLATE_TAR=${TEMPLATE_TAR:-}
DATA=/var/lib/cairn-move-demo
TOKEN=demo-$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
LEASE=10 # seconds: another server may adopt a workspace once its owner's claim runs out

say() { printf '\n\033[1m%s\033[0m\n' "$*"; }
now() { python3 -c 'import time; print(time.time())'; }
since() { python3 -c "import time; print('%.2f' % (time.time() - $1))"; }

# on SERVER SCRIPT: run SCRIPT as root on server A or B, with the settings above
on() {
	local ssh=$SSH_A
	[[ $1 == B ]] && ssh=$SSH_B
	{
		printf 'set -euo pipefail\n'
		for v in BIN DATA TOKEN STORE AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY LEASE; do printf '%s=%q\n' "$v" "${!v}"; done
		printf 'cli() { CAIRN_ENDPOINT=http://127.0.0.1:7600 CAIRN_TOKEN=$TOKEN "$BIN/cairn" "$@"; }\n'
		printf '%s\n' "$2"
	} | $ssh | tr -d '\r'
}
start_engine() { # SERVER [cairnd flags...]
	on "$1" "pkill -x cairnd || true
mkdir -p \$DATA
AWS_ACCESS_KEY_ID=\$AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY=\$AWS_SECRET_ACCESS_KEY CAIRN_TOKEN=\$TOKEN \\
  nohup \$BIN/cairnd --listen 127.0.0.1:7600 --data \$DATA --save-store \"\$STORE\" --lease-ttl \${LEASE}s ${*:2} \\
  </dev/null >\$DATA.log 2>&1 &
for i in \$(seq 150); do curl -sf -o /dev/null http://127.0.0.1:7600/healthz && exit 0; sleep 0.2; done
tail \$DATA.log; exit 1"
}
lose() { # SERVER: its engine and everything in its data folder are gone
	on "$1" "pkill -9 -x cairnd || true
pkill -9 -f \"[r]unsc.*\$DATA\" || true
sleep 1
for m in \$(awk -v d=\"\$DATA\" 'index(\$2, d) == 1 {print \$2}' /proc/mounts | sort -r); do umount -l \"\$m\"; done
rm -rf \"\$DATA\""
}

lose A
lose B

say "1. Server A: an agent starts a 120-step task in its workspace"
if [[ -n $TEMPLATE_TAR ]]; then
	start_engine A --import-template "demo=$TEMPLATE_TAR"
else
	start_engine A
	on A "cli template pull demo $TEMPLATE_IMAGE >/dev/null"
fi
WS=$(on A "cli create --name agent-task --template demo")
on A "base64 -d > /tmp/cairn-move-agent.py <<'EOF'
$(base64 <"$here/agent.py")
EOF
cli put $WS /tmp/cairn-move-agent.py /root/agent.py >/dev/null"
on A "cli exec $WS -- sh -c 'nohup python3 /root/agent.py >/dev/null 2>&1 &'"
sleep 6
echo "workspace $WS, on server A:"
on A "cli exec $WS -- tail -n 1 /root/progress.log"

say "2. Server A saves it mid-task: files, memory and the running process"
t0=$(now)
SAVE=$(on A "cli save $WS --full" | awk '{print $1; exit}')
echo "full save $SAVE in $(since "$t0") s; copying it to object storage..."
on A "for i in \$(seq 600); do
  curl -s -H \"Authorization: Bearer \$TOKEN\" http://127.0.0.1:7600/v1/saves/$SAVE | grep -q '\"uploaded\":true' && exit 0
  sleep 0.5
done
echo 'the save never reached the bucket:'; grep -i upload \$DATA.log | tail -3; exit 1"
echo "in the bucket ($(since "$t0") s after the save started)."

say "3. Server A is lost: engine killed, its data folder wiped"
lose A
on A "ls \$DATA 2>&1 | head -1 || true"

say "4. Server B, empty data folder, same bucket: the workspace comes back under its own ID"
start_engine B
sleep $((LEASE + 1)) # server A's claim on the workspace runs out
t0=$(now)
on B "cli resume --adopt $SAVE"
echo "resumed on server B in $(since "$t0") s"
sleep 3

say "5. The same agent process carries on where it was, its memory intact"
on B "cli exec $WS -- tail -n 3 /root/progress.log"
echo
echo "Clean up: on server B, cairn rm $WS; stop cairnd; delete $DATA there and the save store prefix."
