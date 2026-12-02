#!/bin/bash
# run.sh --lose-a A B [OUT]
#
# One recorded agent session on two real servers, timed, with "start over"
# baselines: an agent sets up a workspace on server A (installs packages,
# builds a result, starts a web app), A saves it in full and is lost, server B
# brings the workspace back from the bucket and the app answers again. Then a
# rewind after a destructive command, three copies, and the same setup done
# from scratch once and three times in parallel for comparison.
#
#   A, B     ssh destinations (user@host) with passwordless sudo, each running
#            cairnd installed by install.sh --server with the same --save-store
#            (an S3-compatible bucket both reach). A short --lease-ttl (e.g.
#            10s) on both keeps the wait for A's claim to run out short.
#   --lose-a required: server A's engine and sandboxes are killed and its data
#            folder moved aside for the move; both are put back at the end.
#   OUT      file prefix for OUT.log (the session) and OUT.json (timings);
#            default ./two-servers-<date>.
#
# Every workspace the run makes is deleted at the end, on both servers.
set -euo pipefail
[ "${1:-}" = --lose-a ] || { sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
A=${2:?server A} B=${3:?server B}
OUT=${4:-./two-servers-$(date +%Y%m%d-%H%M%S)}
HERE=$(cd "$(dirname "$0")" && pwd)
DATA=/var/lib/cairn # install.sh --server's data folder

cli() { local h=$1; shift; ssh -o BatchMode=yes "$h" "$(printf '%q ' cairn "$@")" | tr -d '\r'; }
sx() { local h=$1; shift; ssh -o BatchMode=yes "$h" "$@" | tr -d '\r'; }
ms() { python3 -c 'import time; print(int(time.time()*1000))'; }
log() { printf '%s\n' "$*" | tee -a "$OUT.log"; }
: >"$OUT.log"

# --- before anything: both engines up, the same bucket, room on both disks
for h in "$A" "$B"; do
	sx "$h" 'systemctl is-active --quiet cairnd' || { echo "$h: cairnd is not running" >&2; exit 1; }
	sx "$h" 'sudo -n true' || { echo "$h: needs passwordless sudo" >&2; exit 1; }
	free=$(sx "$h" "df -Pm $DATA | awk 'NR == 2 {print \$4}'")
	[ "$free" -ge 8192 ] || { echo "$h: only $free MiB free under $DATA; the run needs about 8 GiB" >&2; exit 1; }
done
store() { sx "$1" "sudo -n grep -o -- '--save-store [^ ]*' /etc/cairn/cairnd.env || true"; }
[ -n "$(store "$A")" ] && [ "$(store "$A")" = "$(store "$B")" ] ||
	{ echo "A and B must run with the same --save-store (see install.sh --server)" >&2; exit 1; }

# the agent's work: what it takes to rebuild if the workspace is gone
SETUP='set -e
pip install --quiet --root-user-action=ignore --disable-pip-version-check pandas flask
cd /root
python3 - <<PY
import pandas as pd, numpy as np
rows = 200_000
df = pd.DataFrame({"user": np.random.default_rng(1).integers(0, 5000, rows), "amount": np.random.default_rng(2).random(rows) * 100})
df.groupby("user").amount.sum().to_csv("totals.csv")
print("totals.csv", len(df), "rows")
PY
printf "from flask import Flask\napp = Flask(__name__)\n@app.get(\"/\")\ndef index():\n    return open(\"/root/totals.csv\").read()[:200]\n" > app.py
nohup python3 -m flask --app app run --port 8000 >/root/server.log 2>&1 &
for i in $(seq 100); do python3 -c "import urllib.request as u; u.urlopen(\"http://127.0.0.1:8000\")" 2>/dev/null && break; sleep 0.2; done
echo "server up"'
answers='python3 -c "import urllib.request as u; print(\"GET :8000 ->\", u.urlopen(\"http://127.0.0.1:8000\").status)"'

lost=0
cleanup() {
	for w in $(cli "$B" ls 2>/dev/null | awk 'NR > 1 && $2 ~ /^bench-(agent|start-over)/ {print $1}'); do cli "$B" rm "$w" >/dev/null || true; done
	if [ "$lost" = 1 ]; then
		scp -q "$HERE/lose-server.sh" "$A:/tmp/cairn-lose-server.sh"
		sx "$A" "sudo -n sh /tmp/cairn-lose-server.sh restore $DATA" || true
		sleep 3
	fi
	for w in $(cli "$A" ls 2>/dev/null | awk 'NR > 1 && $2 ~ /^bench-(agent|start-over)/ {print $1}'); do cli "$A" rm "$w" >/dev/null || true; done
}
trap cleanup EXIT

model() { sx "$1" 'lscpu | grep -m1 "Model name" | sed "s/.*: *//"'; }
log "## server A: $(model "$A"), $(sx "$A" nproc) cores; cairn $(sx "$A" 'cairn version')"
t=$(ms); WS=$(cli "$A" create --name bench-agent --network); T_create=$(( $(ms) - t ))
log "\$ cairn create --name bench-agent --network      # $WS"
log "agent> pip install pandas flask; build totals.csv; start the app"
t=$(ms); cli "$A" exec "$WS" -- sh -c "$SETUP" | tee -a "$OUT.log"; T_setup=$(( $(ms) - t ))
log "# the agent's setup took $(( T_setup / 1000 )) s"
t=$(ms); SAVE=$(cli "$A" save "$WS" --full | awk '{print $1; exit}'); T_save=$(( $(ms) - t ))
log "\$ cairn save $WS --full      # $SAVE, ${T_save} ms"
t=$(ms)
until cli "$A" saves "$WS" | awk -v s="$SAVE" '$1 == s && $NF == "yes"' | grep -q .; do sleep 0.5; done
T_upload=$(( $(ms) - t ))
log "# in the bucket ${T_upload} ms later"

log "## server A is lost"
scp -q "$HERE/lose-server.sh" "$A:/tmp/cairn-lose-server.sh"
lost=1
sx "$A" "sudo -n sh /tmp/cairn-lose-server.sh lose $DATA" | tee -a "$OUT.log"

log "## server B: $(model "$B"), already running, same bucket"
lease=$(sx "$B" "sudo -n grep -o -- '--lease-ttl [0-9]*s' /etc/cairn/cairnd.env | grep -o '[0-9]*'" || true)
log "# waiting out server A's claim on the workspace (--lease-ttl ${lease:-120}s)"
sleep $(( ${lease:-120} + 2 ))
t=$(ms); cli "$B" resume --adopt "$SAVE" >/dev/null; T_move=$(( $(ms) - t ))
log "\$ cairn resume --adopt $SAVE      # ${T_move} ms"
cli "$B" exec "$WS" -- sh -c "$answers" | tee -a "$OUT.log"
log "agent> find /root -mindepth 1 -delete      # oops"
cli "$B" exec "$WS" -- sh -c 'find /root -mindepth 1 -delete; echo "files in /root: $(ls /root | wc -l)"' | tee -a "$OUT.log"
t=$(ms); cli "$B" resume "$SAVE" >/dev/null; T_rewind=$(( $(ms) - t ))
log "\$ cairn resume $SAVE      # ${T_rewind} ms"
cli "$B" exec "$WS" -- sh -c "ls /root | tr '\n' ' '; echo; $answers" | tee -a "$OUT.log"
t=$(ms); cli "$B" copy "$SAVE" --count 3 >/dev/null; T_copy3=$(( $(ms) - t ))
log "\$ cairn copy $SAVE --count 3      # ${T_copy3} ms"

log "## baselines on server B: starting over"
t=$(ms); W2=$(cli "$B" create --name bench-start-over --network); cli "$B" exec "$W2" -- sh -c "$SETUP" >/dev/null; T_redo=$(( $(ms) - t ))
log "# start over on B (create + the agent's setup): ${T_redo} ms"
t=$(ms)
for i in 1 2 3; do (w=$(cli "$B" create --name "bench-start-over-$i" --network) && cli "$B" exec "$w" -- sh -c "$SETUP" >/dev/null) & done
wait; T_redo3=$(( $(ms) - t ))
log "# 3 workspaces set up from scratch, in parallel: ${T_redo3} ms"

python3 - "$OUT.json" <<PY
import json, sys
t = dict(create=${T_create}, setup=${T_setup}, save=${T_save}, upload=${T_upload}, move=${T_move}, rewind=${T_rewind}, copy3=${T_copy3}, redo=${T_redo}, redo3=${T_redo3})
t["move_pct_of_redo"] = round(100 * t["move"] / t["redo"], 1)
t["rewind_pct_of_redo"] = round(100 * t["rewind"] / t["redo"], 1)
t["copy3_pct_of_redo3"] = round(100 * t["copy3"] / t["redo3"], 1)
json.dump(t, open(sys.argv[1], "w"), indent=1)
print(json.dumps(t, indent=1))
PY
