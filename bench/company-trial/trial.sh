#!/bin/bash
# Company trial on a k3s cluster, in its own namespace: the platform
# team installs Cairn with the Helm chart and its policy file, gives five
# employees keys, and the employees' agents work within the policy.
# Usage (on a k3s server node, as a user with sudo): trial.sh DIR NODE
#   DIR holds: cairn (CLI, linux/amd64), chart/ (the Helm chart),
#   agents.yaml, agents-v2.yaml, values.yaml
# Touches only the namespace cairn-trial; removes it at the end.
set -uo pipefail
dir=$1 node=$2
ns=cairn-trial
K="sudo k3s kubectl"
H="sudo helm --kubeconfig /etc/rancher/k3s/k3s.yaml"
C=$dir/cairn
ok() { echo "PASS  $*"; }
bad() { echo "FAIL  $*"; fails=$((fails+1)); }
fails=0
t() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(t)" 'BEGIN{printf "%.1f", b-a}'; }

if $K get ns $ns >/dev/null 2>&1; then echo "namespace $ns exists: not mine to touch"; exit 1; fi
cleanup() {
  [ -n "${pf:-}" ] && kill $pf 2>/dev/null
  $H uninstall cairn -n $ns --wait >/dev/null 2>&1
  $K delete ns $ns --wait=true --timeout=180s >/dev/null 2>&1
  echo "== removed namespace $ns"
}
trap cleanup EXIT

portforward() {
  [ -n "${pf:-}" ] && kill $pf 2>/dev/null
  $K -n $ns port-forward svc/cairn 7420:7420 >/dev/null 2>&1 &
  pf=$!
  for i in $(seq 1 30); do curl -sf http://127.0.0.1:7420/healthz >/dev/null && return; sleep 1; done
}

echo "== one helm install, policy file included, on $node"
t0=$(t)
$H install cairn $dir/chart -n $ns --create-namespace -f $dir/values.yaml \
  --set-file policy=$dir/agents.yaml --set "nodeSelector.kubernetes\.io/hostname=$node" \
  --wait --timeout 10m >/dev/null 2>&1 \
  && ok "helm install to a ready engine: $(since $t0) s" || { bad "helm install"; $K -n $ns get pods; $K -n $ns logs cairn-0 --tail 30; exit 1; }
portforward
export CAIRN_ENDPOINT=http://127.0.0.1:7420 CAIRN_CONFIG=/tmp/cairn-trial-none.json
ADMIN=$($K -n $ns get secret cairn-token -o jsonpath='{.data.token}' | base64 -d)
admin() { CAIRN_TOKEN=$ADMIN $C "$@"; }
admin policy | head -3

echo "== the platform team gives five employees their own keys, each acting for its employee"
declare -A TOK WS
for u in alice bob carol dan erin; do
  out=$(admin key create "emp-$u" --scope write --own --user "$u@corp.example" 2>&1)
  TOK[$u]=$(echo "$out" | grep -oE 'cairn_[0-9a-f]+' | head -1)
  [ -n "${TOK[$u]}" ] || bad "key for $u: $out"
done
as() { local u=$1; shift; CAIRN_TOKEN=${TOK[$u]} $C "$@"; }
wsjson() { curl -s -H "Authorization: Bearer ${TOK[$1]}" http://127.0.0.1:7420/v1/workspaces/$2; }

echo "== the README quickstart, as written (a stand-in token: no real GitHub call)"
$K -n $ns create secret generic alice-github --from-literal=token=stand-in-not-a-real-token >/dev/null
admin credential set GITHUB_TOKEN --user alice@corp.example --ref k8s://$ns/alice-github/token --host api.github.com >/dev/null && ok "alice's credential recorded as a reference" || bad "credential set"
ws=$(as alice create --allow pypi.org --allow files.pythonhosted.org --allow api.github.com --secret GITHUB_TOKEN 2>&1 | tail -1)
case "$ws" in ws_*) ok "README step: alice's workspace with GitHub and her credential: $ws";; *) bad "README create: $ws";; esac
ph=$(as alice exec $ws -- sh -c 'echo $GITHUB_TOKEN' 2>&1)
case "$ph" in cairn-secret-*) ok "README step: the workspace holds a placeholder";; *) bad "README placeholder: $ph";; esac
out=$(as alice create --network 2>&1); echo "$out" | grep -q forbidden && ok "README step: create --network forbidden" || bad "README --network: $out"
out=$(as alice create --cpus 8 --docker 2>&1); echo "$out" | grep -q forbidden && ok "README step: create --cpus 8 --docker forbidden" || bad "README --cpus 8 --docker: $out"

echo "== each employee's agent gets a computer within the policy"
for u in alice bob carol dan erin; do
  t1=$(t)
  WS[$u]=$(as $u create --name "$u-agent" --allow pypi.org --allow files.pythonhosted.org 2>&1 | tail -1)
  first=$(since $t1)
  as $u exec "${WS[$u]}" -- sh -c "echo '$u notes' > /root/notes.txt" >/dev/null || bad "$u's workspace: ${WS[$u]}"
  echo "      $u: workspace ${WS[$u]} in ${first} s"
done
lim=$(wsjson bob "${WS[bob]}" | python3 -c 'import json,sys; w=json.load(sys.stdin); print(w["limits"].get("cpus"), w["limits"].get("memory_mb"), (w.get("quota") or {}).get("run_seconds"))')
[ "$lim" = "2 4096 28800" ] && ok "bob asked for no limits and got the policy's: 2 CPUs, 4096 MB, 8 h" || bad "bob's limits: $lim"
t2=$(t)
as alice exec "${WS[alice]}" -- pip install --quiet --root-user-action=ignore --disable-pip-version-check requests >/dev/null 2>&1 \
  && ok "alice's agent installs a package from pypi ($(since $t2) s)" || bad "pip install from pypi"
as alice exec "${WS[alice]}" -- python3 -c "import urllib.request as u; u.urlopen('https://example.com', timeout=5)" >/dev/null 2>&1 \
  && bad "alice's agent reached a site off its allow-list" || ok "a site off the allow-list is unreachable"

echo "== flags cannot go past the policy file"
for flags in "--network" "--allow api.github.com" "--cpus 4" "--memory 8192" "--docker"; do
  out=$(as bob create --name wider $flags 2>&1)
  echo "$out" | grep -q forbidden && ok "bob: create $flags refused: $(echo "$out" | sed 's/.*forbidden): //' | cut -c1-110)" || bad "bob: create $flags: $out"
done
a=$(as alice create --name alice-gh --allow api.github.com 2>&1 | tail -1)
case "$a" in ws_*) ok "alice's entry grants api.github.com beyond the default: $a";; *) bad "alice --allow api.github.com: $a";; esac
out=$(as bob apply -f $dir/agents-v2.yaml --yes 2>&1); echo "$out" | grep -q forbidden && ok "bob cannot apply a policy" || bad "bob applied: $out"
out=$(admin apply -f $dir/agents-v2.yaml --yes 2>&1); echo "$out" | grep -q conflict && ok "even the admin cannot apply through the API: the file is the only way" || bad "admin API apply: $out"

for u in alice bob carol dan erin; do
  as $u exec "${WS[$u]}" -- sh -c 'nohup python3 -c "
import time
n=0
while True:
    n+=1; open(\"/root/count\",\"w\").write(str(n)); time.sleep(0.2)" >/dev/null 2>&1 &' >/dev/null
done
sleep 2

echo "== employees are walled off"
seen=$(as bob ls 2>/dev/null | grep -c 'ws_')
[ "$seen" = 1 ] && ok "bob sees only his own workspace" || bad "bob sees $seen workspaces"
as bob exec "${WS[alice]}" -- cat /root/notes.txt >/dev/null 2>&1 && bad "bob ran a command in alice's workspace" || ok "bob cannot touch alice's workspace"

echo "== idle employees cost only storage"
before=$($K -n $ns exec cairn-0 -- sh -c 'grep MemAvailable /proc/meminfo' | awk '{print $2}')
for u in bob carol dan erin; do admin pause "${WS[$u]}" >/dev/null 2>&1; done
sleep 2
after=$($K -n $ns exec cairn-0 -- sh -c 'grep MemAvailable /proc/meminfo' | awk '{print $2}')
echo "      pausing 4 workspaces freed $(( (after-before)/1024 )) MiB"
c1=$(as bob exec "${WS[bob]}" -- cat /root/count 2>/dev/null); sleep 1; c2=$(as bob exec "${WS[bob]}" -- cat /root/count 2>/dev/null)
[ -n "$c1" ] && [ "${c2:-0}" -gt "${c1:-0}" ] && ok "bob's next command wakes his workspace, his agent's process still counting ($c1 -> $c2)" || bad "bob's process after waking: $c1 -> $c2"

echo "== the engine pod restarts: work, processes and the policy come back"
for u in alice carol; do eval "pre_$u=\$(as $u exec \"\${WS[$u]}\" -- cat /root/count 2>/dev/null)"; done
t3=$(t)
$K -n $ns delete pod cairn-0 --wait=false >/dev/null
sleep 5
$K -n $ns rollout status statefulset/cairn --timeout=300s >/dev/null 2>&1
portforward
echo "      engine back in $(since $t3) s"
for u in alice carol; do
  got=$(as $u exec "${WS[$u]}" -- cat /root/notes.txt 2>/dev/null)
  c=$(as $u exec "${WS[$u]}" -- cat /root/count 2>/dev/null); sleep 1; c2=$(as $u exec "${WS[$u]}" -- cat /root/count 2>/dev/null)
  pre=$(eval echo \$pre_$u)
  [ "$got" = "$u notes" ] && [ "${c2:-0}" -gt "${c:-0}" ] && [ "${c:-0}" -ge "${pre:-0}" ] \
    && ok "$u: files kept, agent's process carried on ($pre -> $c -> $c2)" || bad "$u after restart: notes='$got' count $pre -> $c -> $c2"
done
out=$(as bob create --name wider --network 2>&1); echo "$out" | grep -q forbidden && ok "after the restart the policy still holds" || bad "policy after restart: $out"

echo "== the platform team changes the file in git and runs helm upgrade"
t4=$(t)
$H upgrade cairn $dir/chart -n $ns -f $dir/values.yaml --set-file policy=$dir/agents-v2.yaml \
  --set "nodeSelector.kubernetes\.io/hostname=$node" --wait --timeout 5m >/dev/null 2>&1 || bad "helm upgrade"
got=""
for i in $(seq 1 60); do
  got=$(as bob create --name bob-gh --allow api.github.com 2>&1 | tail -1)
  case "$got" in ws_*) break;; esac
  sleep 5
done
case "$got" in ws_*) ok "bob's new grant (api.github.com) in force $(since $t4) s after helm upgrade, no restart";; *) bad "bob's new grant: $got";; esac
admin audit --since 1h --format csv 2>/dev/null | grep policy_apply | tail -2 | cut -c1-220

echo "== the security team reads who did what"
csv=$(admin audit --since 1h --format csv 2>/dev/null)
lines=$(echo "$csv" | wc -l)
keys=$(echo "$csv" | cut -d, -f2 | sort -u | grep -c key_)
refused=$(echo "$csv" | grep -c policy_refused)
applies=$(echo "$csv" | grep -c policy_apply)
[ "$keys" -ge 5 ] && ok "audit: $((lines-1)) actions by $keys keys; $refused refusals by policy; $applies policy applies" || bad "audit shows $keys keys"
code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:7420/audit)
[ "$code" = 200 ] && ok "the /audit page is served" || bad "/audit page: $code"
echo "      engine pod: $($K -n $ns top pod cairn-0 --no-headers 2>/dev/null || echo 'no metrics')"

echo "== $fails failures"
