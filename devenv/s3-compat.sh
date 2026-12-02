#!/bin/bash
# s3-compat.sh [STORE...]: Cairn's object storage against real S3-compatible
# stores, one after another. Each store runs in a container on this host
# (Linux, Docker, Go, run as root), gets a bucket and a key, and is tested by
#   - TestRealS3 (internal/objstore): signatures, multipart uploads, listing,
#     deletes and the conditional writes leases rely on;
#   - G6.5.3 (acceptance): a save and its base uploaded, the local copy lost,
#     a copy restored from the store, verified.
# Stores: seaweedfs garage rustfs versitygw (default: all). MinIO's images
# need a login to pull and are not included.
set -uo pipefail
cd "$(dirname "$0")/.."
export PATH=/usr/local/go/bin:$PATH GOFLAGS=-buildvcs=false
stores=("$@")
[ ${#stores[@]} -gt 0 ] || stores=(seaweedfs garage rustfs versitygw)
key=cairntestkey secret=cairntestsecret0123456789 bucket=cairn
work=$(mktemp -d /tmp/s3-compat-XXXXXX)
results=()

wait_http() { # URL: until it answers at all (any status)
	for _ in $(seq 120); do curl -s -o /dev/null "$1" && return 0; sleep 0.5; done
	return 1
}
mkbucket() { # ENDPOINT REGION: create the bucket with a signed request
	curl -sf --aws-sigv4 "aws:amz:$2:s3" --user "$key:$secret" -X PUT "$1/$bucket" -o /dev/null
}

start_seaweedfs() {
	docker run -d --name s3c-seaweedfs -p 127.0.0.1:18401:8333 chrislusf/seaweedfs:latest server -s3 -dir=/data >/dev/null &&
		wait_http http://127.0.0.1:18401 && sleep 2 &&
		curl -sf -X PUT http://127.0.0.1:18401/$bucket -o /dev/null
	endpoint=http://127.0.0.1:18401 region=us-east-1
}

start_garage() {
	mkdir -p "$work/garage"
	cat >"$work/garage/garage.toml" <<EOF
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
[s3_api]
s3_region = "garage"
api_bind_addr = "[::]:3900"
root_domain = ".s3.garage.localhost"
EOF
	docker run -d --name s3c-garage -p 127.0.0.1:18402:3900 -v "$work/garage/garage.toml:/etc/garage.toml" dxflrs/garage:${GARAGE_TAG:-v2.1.0} >/dev/null || return 1
	local g="docker exec s3c-garage /garage" node
	for _ in $(seq 60); do node=$($g status 2>/dev/null | awk '/^[0-9a-f]{16}/{print $1; exit}'); [ -n "$node" ] && break; sleep 0.5; done
	[ -n "$node" ] || return 1
	$g layout assign -z dc1 -c 1G "$node" >/dev/null && $g layout apply --version 1 >/dev/null &&
		$g bucket create $bucket >/dev/null || return 1
	local out
	out=$($g key create cairn-test) || return 1
	key=$(awk '/Key ID/{print $NF}' <<<"$out") secret=$(awk '/Secret key/{print $NF}' <<<"$out")
	$g bucket allow --read --write --owner $bucket --key cairn-test >/dev/null || return 1
	endpoint=http://127.0.0.1:18402 region=garage
}

start_rustfs() {
	docker run -d --name s3c-rustfs -p 127.0.0.1:18403:9000 -e RUSTFS_ACCESS_KEY=$key -e RUSTFS_SECRET_KEY=$secret rustfs/rustfs:latest >/dev/null &&
		wait_http http://127.0.0.1:18403 && sleep 2 && mkbucket http://127.0.0.1:18403 us-east-1
	endpoint=http://127.0.0.1:18403 region=us-east-1
}

start_versitygw() {
	docker run -d --name s3c-versitygw -p 127.0.0.1:18404:7070 -e ROOT_ACCESS_KEY=$key -e ROOT_SECRET_KEY=$secret \
		versity/versitygw:latest --port :7070 posix /tmp >/dev/null &&
		wait_http http://127.0.0.1:18404 && sleep 1 && mkbucket http://127.0.0.1:18404 us-east-1
	endpoint=http://127.0.0.1:18404 region=us-east-1
}

for s in "${stores[@]}"; do
	docker rm -f "s3c-$s" >/dev/null 2>&1
	key=cairntestkey secret=cairntestsecret0123456789
	echo "== $s"
	if ! "start_$s"; then
		echo "   could not start $s:"; docker logs --tail 20 "s3c-$s" 2>&1 | sed 's/^/   | /'
		results+=("$s: could not start"); docker rm -f "s3c-$s" >/dev/null 2>&1; continue
	fi
	export CAIRN_TEST_S3="s3://$bucket/run-$$?endpoint=$endpoint&region=$region" AWS_ACCESS_KEY_ID=$key AWS_SECRET_ACCESS_KEY=$secret
	go test -count=1 ./internal/objstore -run TestRealS3 -v >"$work/$s-client.log" 2>&1; c=$?
	go test -count=1 ./acceptance -run 'TestEndGoals/G6_/G6.5_/G6.5.3' -v >"$work/$s-engine.log" 2>&1; a=$?
	grep -q -- '--- SKIP' "$work/$s-engine.log" && a=2
	client=$([ $c = 0 ] && echo pass || echo FAIL)
	# a store that ignores If-None-Match/If-Match works for saves, but cannot
	# hold leases (a workspace must never run on two servers): say so apart
	if [ $c != 0 ] && grep -q 'want ErrPrecondition' "$work/$s-client.log" && ! grep -qE 's3_test.go:[0-9]+: (put|list|after delete|[^:]*: got)' "$work/$s-client.log"; then
		client="pass, but NO conditional writes (no leases)"
	fi
	r="$s: client $client, engine $([ $a = 0 ] && echo pass || { [ $a = 2 ] && echo SKIPPED || echo FAIL; })"
	echo "   $r"
	[ $c = 0 ] || grep -E 's3_test.go:[0-9]+' "$work/$s-client.log" | head -3 | sed 's/^/   | /'
	[ $a = 0 ] || grep -E '(g6_objects|env).go:[0-9]+' "$work/$s-engine.log" | head -3 | sed 's/^/   | /'
	results+=("$r")
	docker rm -f "s3c-$s" >/dev/null
done
echo; printf '%s\n' "${results[@]}"; echo "logs: $work"
! printf '%s\n' "${results[@]}" | grep -qE 'FAIL|could not|SKIPPED'
