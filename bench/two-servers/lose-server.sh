#!/bin/sh
# lose-server.sh lose|restore DATA_DIR
#
# lose: the server is lost as far as Cairn is concerned. Its engine and every
# sandbox are killed and its data folder is moved aside to DATA_DIR.lost (kept,
# not deleted). restore: puts that folder back and starts the engine again,
# leaving the server as it was before the benchmark. Run as root on server A.
set -eu
cmd=${1:?usage: lose-server.sh lose|restore DATA_DIR}
data=${2:?usage: lose-server.sh lose|restore DATA_DIR}
case $cmd in
lose)
	[ ! -e "$data.lost" ] || { echo "$data.lost already exists: restore it first" >&2; exit 1; }
	systemctl kill -s KILL cairnd || true
	systemctl stop cairnd || true
	pkill -9 -f "[r]unsc.*$data" || true
	sleep 1
	awk -v d="$data" 'index($2, d) == 1 {print $2}' /proc/mounts | sort -r | while read -r m; do umount -l "$m"; done
	mv "$data" "$data.lost"
	echo "server A: engine stopped, $data moved to $data.lost"
	;;
restore)
	[ -d "$data.lost" ] || { echo "nothing to restore: no $data.lost" >&2; exit 1; }
	systemctl stop cairnd || true
	pkill -9 -f "[r]unsc.*$data" || true
	sleep 1
	awk -v d="$data" 'index($2, d) == 1 {print $2}' /proc/mounts | sort -r | while read -r m; do umount -l "$m"; done
	rm -rf "$data" # what the engine made while the old folder was away (empty)
	mv "$data.lost" "$data"
	systemctl start cairnd
	echo "server A: $data restored, engine started"
	;;
*)
	echo "usage: lose-server.sh lose|restore DATA_DIR" >&2
	exit 2
	;;
esac
