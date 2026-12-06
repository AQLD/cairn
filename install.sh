#!/bin/sh
# Installs Cairn from the latest GitHub release (or CAIRN_VERSION), checking
# every download against the release's SHA256SUMS, and SHA256SUMS's Sigstore
# signature when cosign is installed.
#
# The CLI (macOS or Linux):
#
#   curl -fsSL https://raw.githubusercontent.com/AQLD/cairn/main/install.sh | sh
#
# then `cairn up` (an engine in Docker) and `cairn setup --project` in a
# repository (connects Claude Code, Codex, pi and Cursor).
#
# A server (Linux with systemd, as root): the engine as a service, gVisor, and
# the CLI, checked end to end before it says it is done. Run it again to
# upgrade; workspaces, saves and the token are kept.
#
#   curl -fsSL https://raw.githubusercontent.com/AQLD/cairn/main/install.sh | sudo sh -s -- --server
#
# Server options (also as environment variables):
#   --version V        CAIRN_VERSION     a release tag such as v0.3.1
#   --listen ADDR      CAIRN_LISTEN      API address (default 127.0.0.1:7420;
#                                        beyond localhost, put TLS in front or
#                                        use cairnd --tls-cert/--tls-key)
#   --data DIR         CAIRN_DATA        engine data (default /var/lib/cairn)
#   --save-store URL   CAIRN_SAVE_STORE  keep every save in S3-compatible storage
#                                        (credentials: add AWS_ACCESS_KEY_ID and
#                                        AWS_SECRET_ACCESS_KEY to /etc/cairn/cairnd.env)
#   --template N=IMG   CAIRN_TEMPLATE    default template: an image from a registry
#                                        (python=python:3.12-slim) or a root
#                                        filesystem tar on the server (N=/path.tar,
#                                        no network needed); "" for none
#   --no-start         CAIRN_NO_START=1  install, but do not start or check it
#   --dry-run          CAIRN_DRY_RUN=1   say what would be done, change nothing
# Uninstall: sudo cairn-uninstall.sh (--purge also deletes workspaces and saves).
#
# Both:
# CAIRN_INSTALL   where to put the CLI (default: /usr/local/bin if writable,
#                 else ~/.local/bin; --server: /usr/local/bin)
# CAIRN_DOWNLOAD_BASE  where release files are (default: the GitHub release
#                 for the version; a mirror for offline networks)
# CAIRN_REQUIRE_SIGNATURE=1  refuse to install without checking the signature
# CAIRN_COSIGN_KEY  a public key to check the signature with, instead of the
#                 release workflow's identity (a mirror that signs itself)
#
# Everything is in functions and runs from the last line, so a download cut
# short runs nothing.
set -eu

repo=AQLD/cairn
say() { printf '%s\n' "$*" >&2; }
step() { printf '\033[1m==> %s\033[0m\n' "$*" >&2; }
die() {
	say "cairn install: $*"
	exit 1
}
need() { command -v "$1" >/dev/null 2>&1 || die "needs $1"; }
# run: a command that changes the machine (only said, with --dry-run)
run() {
	if [ "${dry:-0}" = 1 ]; then
		say "  would run: $*"
	else
		"$@"
	fi
}

# fetch_release downloads and checks the archive for $os/$arch into $tmp,
# leaving it extracted at $tmp/$name.
fetch_release() {
	version=${CAIRN_VERSION:-}
	if [ -z "$version" ] && [ -n "${CAIRN_DOWNLOAD_BASE:-}" ]; then
		die "CAIRN_DOWNLOAD_BASE needs CAIRN_VERSION"
	fi
	if [ -z "$version" ]; then
		# the redirect of /releases/latest names the newest release's tag
		version=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest" | sed 's#.*/tag/##')
		case $version in
		v*) ;;
		*) die "no release found yet; with Go installed: go install github.com/$repo/cmd/cairn@latest" ;;
		esac
	fi

	name="cairn_${version}_${os}_${arch}"
	base=${CAIRN_DOWNLOAD_BASE:-"https://github.com/$repo/releases/download/$version"}

	say "downloading cairn $version for $os/$arch"
	curl -fsSL -o "$tmp/$name.tar.gz" "$base/$name.tar.gz" || die "could not download $base/$name.tar.gz"
	curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" || die "could not download SHA256SUMS"

	# SHA256SUMS is what everything else is checked against: check it first
	signed=1
	curl -fsSL -o "$tmp/SHA256SUMS.sigstore.json" "$base/SHA256SUMS.sigstore.json" 2>/dev/null || signed=0
	if [ "$signed" = 0 ]; then
		# only releases from before signing began may lack a signature: for any
		# other, a missing one is an attack (stripping it to skip the check)
		case $version in
		v0.1.0 | v0.2.0) ;;
		*) if command -v cosign >/dev/null 2>&1 || [ "${CAIRN_REQUIRE_SIGNATURE:-}" = 1 ]; then
			die "$version has no signature (SHA256SUMS.sigstore.json); refusing to install it"
		fi ;;
		esac
		[ "${CAIRN_REQUIRE_SIGNATURE:-}" = 1 ] && die "$version is not signed, and CAIRN_REQUIRE_SIGNATURE=1"
		say "note: $version is not signed; the download is checked against SHA256SUMS"
	elif command -v cosign >/dev/null 2>&1; then
		if [ -n "${CAIRN_COSIGN_KEY:-}" ]; then
			cosign verify-blob --key "$CAIRN_COSIGN_KEY" --bundle "$tmp/SHA256SUMS.sigstore.json" "$tmp/SHA256SUMS" >/dev/null 2>&1 ||
				die "SHA256SUMS signature does not verify with $CAIRN_COSIGN_KEY"
		else
			cosign verify-blob --bundle "$tmp/SHA256SUMS.sigstore.json" \
				--certificate-identity "https://github.com/$repo/.github/workflows/release.yml@refs/tags/$version" \
				--certificate-oidc-issuer https://token.actions.githubusercontent.com "$tmp/SHA256SUMS" >/dev/null 2>&1 ||
				die "SHA256SUMS signature does not verify: not signed by $repo's release workflow for $version"
		fi
		say "signature checked"
	elif [ "${CAIRN_REQUIRE_SIGNATURE:-}" = 1 ]; then
		die "CAIRN_REQUIRE_SIGNATURE=1 but cosign is not installed (https://docs.sigstore.dev/cosign/system_config/installation/)"
	else
		say "note: signature not checked (install cosign to check it); the download is checked against SHA256SUMS"
	fi

	want=$(grep " $name.tar.gz\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)
	[ -n "$want" ] || die "$name.tar.gz is not in SHA256SUMS"
	got=$(sha256 "$tmp/$name.tar.gz")
	[ "$got" = "$want" ] || die "checksum mismatch for $name.tar.gz (got $got, want $want)"

	tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

# put SRC DEST MODE: replace DEST atomically, so a running program (an agent's
# MCP server, the engine) is never left with half a binary
put() {
	run cp "$1" "$2.new"
	run chmod "$3" "$2.new"
	run mv -f "$2.new" "$2"
}

install_cli() {
	fetch_release
	dest=${CAIRN_INSTALL:-}
	if [ -z "$dest" ]; then
		if [ -w /usr/local/bin ]; then dest=/usr/local/bin; else dest="$HOME/.local/bin"; fi
	fi
	mkdir -p "$dest"
	put "$tmp/$name/cairn" "$dest/cairn" 755
	say "installed $dest/cairn ($("$dest/cairn" version 2>/dev/null || echo "$version"))"

	case ":$PATH:" in
	*":$dest:"*) ;;
	*) say "note: $dest is not on your PATH; add it, e.g. export PATH=\"$dest:\$PATH\"" ;;
	esac

	say ""
	say "next:"
	say "  cairn up                    # a local engine in Docker (gVisor workspaces)"
	say "  cd your-project && cairn setup --project   # connect Claude Code, Codex, pi, Cursor"
	say "on a Linux server, the engine as a service instead:"
	say "  curl -fsSL https://raw.githubusercontent.com/$repo/main/install.sh | sudo sh -s -- --server"
}

# --- server -------------------------------------------------------------------

# Where a server install puts things. The CAIRN_SERVER_* overrides exist for
# the installer's own tests, which install side by side with a real one.
server_paths() {
	bindir=${CAIRN_INSTALL:-/usr/local/bin}
	etc=${CAIRN_SERVER_ETC:-/etc/cairn}
	unitdir=${CAIRN_SERVER_UNIT_DIR:-/etc/systemd/system}
	service=${CAIRN_SERVER_SERVICE:-cairnd}
	gvisor=${CAIRN_SERVER_GVISOR:-/opt/gvisor}
	data=${CAIRN_DATA:-/var/lib/cairn}
	listen=${CAIRN_LISTEN:-127.0.0.1:7420}
	template=${CAIRN_TEMPLATE-python=python:3.12-slim}
}

# preflight checks what the engine needs, installing missing tools from the
# system's packages, and stops with the fix for anything else.
preflight() {
	step "checking this machine"
	[ "$os" = linux ] || die "--server needs Linux (on macOS, \`cairn up\` runs an engine in Docker)"
	[ "$(id -u)" = 0 ] || die "--server needs root: curl -fsSL https://raw.githubusercontent.com/$repo/main/install.sh | sudo sh -s -- --server"
	[ -d /run/systemd/system ] || die "--server needs systemd (without it: sudo cairn up --native runs the engine as a background process)"
	[ -f /sys/fs/cgroup/cgroup.controllers ] || die "needs cgroup v2 (unified hierarchy); on older distributions boot with systemd.unified_cgroup_hierarchy=1"
	missing=""
	command -v mkfs.ext4 >/dev/null 2>&1 || missing="$missing e2fsprogs"
	command -v iptables >/dev/null 2>&1 || missing="$missing iptables"
	command -v ip >/dev/null 2>&1 || missing="$missing iproute2"
	if [ -n "$missing" ]; then
		if command -v apt-get >/dev/null 2>&1; then
			say "installing$missing"
			run apt-get update -qq >/dev/null
			run apt-get install -y -qq $missing >/dev/null
		elif command -v dnf >/dev/null 2>&1; then
			missing=$(echo "$missing" | sed 's/iproute2/iproute/')
			say "installing$missing"
			run dnf install -y -q $missing >/dev/null
		else
			die "needs$missing: install them with your package manager"
		fi
	fi
	[ -e /dev/loop-control ] || run modprobe loop 2>/dev/null || say "note: no loop devices; workspace disk sizes will not be enforced"
	# free space where the data goes (or the nearest existing parent)
	d=$data
	while [ ! -d "$d" ]; do d=$(dirname "$d"); done
	free_kb=$(df -Pk "$d" | awk 'NR == 2 {print $4}')
	if [ "${free_kb:-0}" -lt 10485760 ]; then
		say "note: $(($free_kb / 1048576)) GB free under $d; workspaces and saves want 10 GB or more"
	fi
}

# gvisor_release is the gVisor release this Cairn release was tested with:
# deploy/versions.env, in the archive (or, for releases from before it was,
# at the release's tag).
gvisor_release() {
	vf="$tmp/$name/versions.env"
	if [ ! -f "$vf" ]; then
		curl -fsSL -o "$tmp/versions.env" "https://raw.githubusercontent.com/$repo/$version/deploy/versions.env" ||
			die "could not find which gVisor release $version needs"
		vf="$tmp/versions.env"
	fi
	runsc_release=$(sed -n 's/^RUNSC_RELEASE=//p' "$vf")
	[ -n "$runsc_release" ] || die "no RUNSC_RELEASE in $vf"
}

# install_gvisor puts runsc for $runsc_release under $gvisor/<release>,
# checked against gVisor's published SHA-512, and points runsc at it. Older
# releases stay: a full save (and so a paused workspace) restores only with
# the release that made it.
install_gvisor() {
	case $arch in amd64) garch=x86_64 ;; arm64) garch=aarch64 ;; esac
	dir=$gvisor/$runsc_release
	if [ -x "$dir/runsc" ]; then
		say "gVisor $runsc_release already installed"
	else
		step "installing gVisor $runsc_release"
		# gVisor publishes each release as a whole archive: zstd (smaller) if
		# this machine can unpack it, else bzip2
		if command -v zstd >/dev/null 2>&1; then
			ext=tar.zstd unpack="zstd -dc"
		else
			need bzip2
			ext=tar.bz2 unpack="bzip2 -dc"
		fi
		url=https://storage.googleapis.com/gvisor/releases/release/$runsc_release/$garch/gvisor.$ext
		curl -fsSL --retry 3 -o "$tmp/gvisor.$ext" "$url" || die "could not download $url"
		curl -fsSL --retry 3 -o "$tmp/gvisor.sha512" "$url.sha512" || die "could not download $url.sha512"
		want=$(cut -d' ' -f1 <"$tmp/gvisor.sha512")
		got=$(sha512sum "$tmp/gvisor.$ext" | cut -d' ' -f1)
		[ "$got" = "$want" ] || die "gVisor $runsc_release checksum mismatch (got $got, want $want)"
		if [ "$dry" = 1 ]; then
			say "  would unpack gVisor $runsc_release into $dir"
		else
			# unpacked next to where it goes and renamed in, so a failed
			# install never leaves half a release under its name
			mkdir -p "$gvisor"
			part=$(mktemp -d "$gvisor/.partial-XXXXXX")
			$unpack "$tmp/gvisor.$ext" | tar -x -C "$part"
			[ -x "$part/runsc" ] || die "gVisor $runsc_release archive has no runsc (left in $part)"
			chmod 755 "$part"
			mv "$part" "$dir"
			# what this installer put here, and so what the uninstaller may
			# remove: a gVisor that was here already belongs to someone else
			echo "$runsc_release" >>"$gvisor/.installed-by-cairn"
		fi
	fi
	run ln -sfn "$dir/runsc" "$bindir/runsc"
}

write_config() {
	envf=$etc/cairnd.env
	run mkdir -p "$etc" "$data"
	run chmod 700 "$etc"
	if [ -f "$envf" ]; then
		say "keeping $envf (its token and settings)"
		return
	fi
	token=$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')
	args="--listen $listen --data $data --runsc $bindir/runsc --shutdown-timeout 2m"
	case $template in
	"") ;;
	*=*.tar) args="$args --import-template $template --default-template ${template%%=*}" ;; # a root filesystem tar on this server
	*) args="$args --pull-template $template --default-template ${template%%=*}" ;;          # an image from a registry
	esac
	[ -n "${CAIRN_SAVE_STORE:-}" ] && args="$args --save-store $CAIRN_SAVE_STORE"
	if [ "$dry" = 1 ]; then
		say "  would write $envf (a new token; CAIRND_ARGS=$args)"
		return
	fi
	(umask 077 && cat >"$envf") <<EOF
# Settings for the Cairn engine ($service.service). Edit, then:
#   sudo systemctl restart $service
# The token every API request needs; keep it secret.
CAIRN_TOKEN=$token
# cairnd's flags: cairnd -h lists them all.
CAIRND_ARGS=$args
# For --save-store: AWS_ACCESS_KEY_ID=... and AWS_SECRET_ACCESS_KEY=...
EOF
}

write_unit() {
	unit=$unitdir/$service.service
	if [ "$dry" = 1 ]; then
		say "  would write $unit"
		return
	fi
	cat >"$unit.new" <<EOF
[Unit]
Description=Cairn engine: agent workspaces on gVisor
Documentation=https://github.com/$repo
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
EnvironmentFile=$etc/cairnd.env
ExecStart=$bindir/cairnd \$CAIRND_ARGS
# Workspaces are gVisor sandboxes in cgroups of their own (/cairn/...): a
# restart of the engine adopts them, so only the engine itself is stopped.
KillMode=process
Restart=always
RestartSec=5s
# On stop the engine pauses every workspace (a full save each) so their
# processes come back on start; give it its own shutdown timeout and more.
TimeoutStopSec=150
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
	mv -f "$unit.new" "$unit"
}

write_uninstall() {
	u=$bindir/cairn-uninstall.sh
	if [ "$dry" = 1 ]; then
		say "  would write $u"
		return
	fi
	cat >"$u.new" <<EOF
#!/bin/sh
# Removes the Cairn engine service and its binaries. Workspaces, saves and
# settings stay unless --purge, which deletes $data, $etc and the gVisor
# releases this installer put in $gvisor (one that was there before stays).
set -eu
[ "\$(id -u)" = 0 ] || { echo "run as root: sudo \$0 \$*" >&2; exit 1; }
purge=0
[ "\${1:-}" = --purge ] && purge=1
# stopping pauses every workspace (its processes kept, for a reinstall)
systemctl disable --now $service >/dev/null 2>&1 || true
rm -f $unitdir/$service.service
systemctl daemon-reload
rm -f $bindir/cairnd $bindir/cairn-init $bindir/cairn
# runsc only if it points at a gVisor release this installer put there
mine=$gvisor/.installed-by-cairn
case "\$(readlink $bindir/runsc 2>/dev/null)" in
$gvisor/*/runsc)
	rel=\$(basename "\$(dirname "\$(readlink $bindir/runsc)")")
	grep -qx "\$rel" "\$mine" 2>/dev/null && rm -f $bindir/runsc ;;
esac
if [ \$purge = 1 ]; then
	# anything still mounted under the data folder first, deepest first
	awk -v d=$data 'index(\$2, d) == 1 {print \$2}' /proc/mounts | sort -r | while read -r m; do umount -l "\$m" || true; done
	rm -rf $data $etc
	if [ -f "\$mine" ]; then
		while read -r rel; do
			case "\$rel" in "" | . | .. | */*) continue ;; esac
			rm -rf "$gvisor/\$rel"
		done <"\$mine"
		rm -f "\$mine"
		rmdir $gvisor 2>/dev/null || true
	fi
	rm -f "\$0"
	echo "Cairn removed, with every workspace and save." >&2
else
	# this script stays, for --purge later; a reinstall replaces it
	echo "Cairn removed; workspaces and saves kept in $data (reinstall to use them again, or sudo \$0 --purge to delete them)." >&2
fi
EOF
	chmod 755 "$u.new"
	mv -f "$u.new" "$u"
}

# client_config lets root and the user who ran sudo use the CLI at once.
client_config() {
	[ "$dry" = 1 ] && return
	tok=$(sed -n 's/^CAIRN_TOKEN=//p' "$etc/cairnd.env")
	host=${listen%:*}
	case $host in "" | 0.0.0.0 | "[::]") host=127.0.0.1 ;; esac
	cfg="{\"endpoint\": \"http://$host:${listen##*:}\", \"token\": \"$tok\"}"
	for h in /root ${SUDO_USER:+$(getent passwd "$SUDO_USER" | cut -d: -f6)}; do
		[ -d "$h" ] || continue
		owner=root
		[ "$h" = /root ] || owner=$SUDO_USER
		if [ -n "${CAIRN_SERVER_CONFIG:-}" ]; then # tests: one file, given
			f=$CAIRN_SERVER_CONFIG
		else
			f=$h/.config/cairn/config.json
		fi
		mkdir -p "$(dirname "$f")"
		(umask 077 && printf '%s\n' "$cfg" >"$f.new" && mv -f "$f.new" "$f")
		chown "$owner:" "$f" "$(dirname "$f")" 2>/dev/null || true
		if [ -n "${CAIRN_SERVER_CONFIG:-}" ]; then break; fi
	done
}

# start_and_check (re)starts the engine and proves it works: a workspace is
# created, runs a command and is deleted.
start_and_check() {
	run systemctl daemon-reload
	run systemctl enable "$service" >/dev/null 2>&1
	if [ "$dry" = 1 ]; then
		say "  would restart $service and check it with a workspace"
		return
	fi
	if systemctl is-active --quiet "$service"; then
		step "restarting the engine (workspaces pause and come back)"
	else
		step "starting the engine"
	fi
	systemctl restart "$service"
	export CAIRN_CONFIG="${CAIRN_SERVER_CONFIG:-/root/.config/cairn/config.json}"
	cli=$bindir/cairn
	i=0
	until "$cli" info >/dev/null 2>&1; do
		i=$((i + 1))
		if [ $i -gt 90 ] || ! systemctl is-active --quiet "$service"; then
			journalctl -u "$service" -n 20 --no-pager >&2 || true
			die "the engine did not come up (journalctl -u $service)"
		fi
		sleep 1
	done
	step "checking it with a workspace"
	# the first start pulls the default template, so allow for a slow network
	i=0
	while ! ws=$("$cli" create --name install-check 2>"$tmp/create.err"); do
		i=$((i + 1))
		if [ $i -gt 60 ]; then
			cat "$tmp/create.err" >&2
			die "could not create a workspace (journalctl -u $service)"
		fi
		sleep 2
	done
	out=$("$cli" exec "$ws" -- sh -c 'echo ok from $(uname -s)' 2>&1) || {
		"$cli" rm "$ws" >/dev/null 2>&1 || true
		die "a command in a workspace failed: $out"
	}
	"$cli" rm "$ws" >/dev/null
	say "a workspace ran a command: $out"
}

install_server() {
	server_paths
	preflight
	fetch_release
	[ -x "$tmp/$name/cairnd" ] || die "$name has no cairnd (a CLI-only build?)"
	gvisor_release
	step "installing cairn $version"
	run mkdir -p "$bindir"
	for b in cairnd cairn-init cairn; do put "$tmp/$name/$b" "$bindir/$b" 755; done
	install_gvisor
	if [ "$dry" != 1 ] && ! grep -qs '^net.ipv4.ip_forward *= *1' /etc/sysctl.d/90-cairn.conf; then
		# workspaces reach the network through NAT from their own namespaces
		printf '# workspaces reach the network through NAT from their own namespaces\nnet.ipv4.ip_forward = 1\n' >/etc/sysctl.d/90-cairn.conf
		sysctl -q -p /etc/sysctl.d/90-cairn.conf >/dev/null || true
	fi
	write_config
	write_unit
	write_uninstall
	client_config
	if [ "${CAIRN_NO_START:-}" = 1 ]; then
		run systemctl daemon-reload
		say "installed; start it with: sudo systemctl enable --now $service"
		return
	fi
	start_and_check
	[ "$dry" = 1 ] && return
	say ""
	say "Cairn $version is running ($service.service), API on $listen."
	say "  token:    sudo grep CAIRN_TOKEN $etc/cairnd.env"
	say "  settings: $etc/cairnd.env (then sudo systemctl restart $service)"
	say "  logs:     journalctl -u $service -f"
	say "  remove:   sudo cairn-uninstall.sh  (--purge deletes workspaces too)"
	say ""
	say "try it:"
	say "  ws=\$(cairn create) && cairn exec \$ws -- python3 -c 'print(\"hello from a sandbox\")'"
	case $listen in
	127.0.0.1:* | localhost:*)
		say "from another machine: ssh -L 7420:localhost:${listen##*:} this-server, then on that machine"
		say "  CAIRN_ENDPOINT=http://127.0.0.1:7420 CAIRN_TOKEN=<token> cairn status"
		;;
	esac
}

main() {
	server=0
	dry=${CAIRN_DRY_RUN:-0}
	while [ $# -gt 0 ]; do
		case $1 in
		--server) server=1 ;;
		--dry-run) dry=1 ;;
		--no-start) CAIRN_NO_START=1 ;;
		--version) CAIRN_VERSION=${2:?--version needs a value}; shift ;;
		--listen) CAIRN_LISTEN=${2:?--listen needs a value}; shift ;;
		--data) CAIRN_DATA=${2:?--data needs a value}; shift ;;
		--save-store) CAIRN_SAVE_STORE=${2:?--save-store needs a value}; shift ;;
		--template) CAIRN_TEMPLATE=${2?--template needs a value}; shift ;;
		-h | --help) sed -n '2,/^set -eu/p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//;/^set -eu/d' >&2 || say "see https://github.com/$repo/blob/main/install.sh"; exit 0 ;;
		*) die "unknown option $1 (--help lists them)" ;;
		esac
		shift
	done
	need curl
	need tar
	need uname
	case $(uname -s) in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) die "unsupported system $(uname -s) (macOS and Linux only; on Windows use WSL)" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) die "unsupported CPU $(uname -m)" ;;
	esac
	tmp=$(mktemp -d)
	# never fail silently: set -e stops at the first failed command, so say so
	trap 'st=$?; rm -rf "$tmp"; [ $st = 0 ] || say "cairn install: stopped (exit $st) before finishing; nothing after the last step above was done"' EXIT
	[ "$dry" = 1 ] && say "dry run: nothing will be changed"
	if [ "$server" = 1 ]; then
		install_server
	else
		install_cli
	fi
}

main "$@"
