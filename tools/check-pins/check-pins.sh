#!/usr/bin/env bash
# Compares the version pins Dependabot cannot see with their upstream releases.
set -euo pipefail

usage() {
	cat <<'USAGE'
usage: check-pins.sh [repository-root]

Compares the Go floor (go.mod and Makefile), the nfpm pin (Makefile) and the
govulncheck pin (ci.yml) with the newest upstream releases.
The default root is this repository. GH_TOKEN, when set, authenticates the
GitHub API request.

exit status: 0 all current, 1 a pin is behind, 2 a check could not be made
USAGE
}

case "${1:-}" in
-h | --help)
	usage
	exit 0
	;;
-*)
	usage >&2
	exit 2
	;;
esac
[ $# -le 1 ] || {
	usage >&2
	exit 2
}
root=${1:-$(cd "$(dirname "$0")/../.." && pwd)}

die() {
	echo "check-pins: $*" >&2
	exit 2
}

# first_match <sed expression> <file>: the captured text of the first matching line.
first_match() {
	sed -n "$1" "$2" | head -n 1
}

fetch() {
	curl -fsSL --retry 3 --max-time 30 "$@"
}

behind=0
# compare <name> <pinned> <latest>
compare() {
	[ -n "$2" ] || die "cannot find the $1 pin"
	[ -n "$3" ] || die "cannot determine the latest version for $1"
	if [ "$2" != "$3" ] && [ "$(printf '%s\n%s\n' "$2" "$3" | sort -V | head -n 1)" = "$2" ]; then
		echo "$1 is behind: pinned $2, latest $3"
		behind=1
	else
		echo "$1 is current: pinned $2, latest $3"
	fi
}

# To add a pin: fetch its latest version, read the pinned one, call compare.
go_json=$(fetch 'https://go.dev/dl/?mode=json') || die "cannot fetch the Go releases"
go_latest=$(sed -n 's/.*"version": *"go\([0-9.]*\)".*/\1/p' <<<"$go_json" | sort -V | tail -n 1)
compare 'go.mod go line' "$(first_match 's/^go \([0-9.]*\)$/\1/p' "$root/go.mod")" "$go_latest"
compare 'GO_RELEASE_MIN' "$(first_match 's/^GO_RELEASE_MIN ?= *\([0-9.]*\).*/\1/p' "$root/Makefile")" "$go_latest"

auth=()
[ -z "${GH_TOKEN:-}" ] || auth=(-H "Authorization: Bearer $GH_TOKEN")
nfpm_json=$(fetch ${auth[@]+"${auth[@]}"} https://api.github.com/repos/goreleaser/nfpm/releases/latest) || die "cannot fetch the latest nfpm release"
compare nfpm "$(first_match 's/^NFPM_VERSION := *\(v[0-9.]*\).*/\1/p' "$root/Makefile")" \
	"$(sed -n 's/.*"tag_name": *"\(v[0-9.]*\)".*/\1/p' <<<"$nfpm_json")"

vuln_json=$(fetch https://proxy.golang.org/golang.org/x/vuln/@latest) || die "cannot fetch the latest govulncheck release"
compare govulncheck "$(first_match 's/.*govulncheck@\(v[0-9.]*\).*/\1/p' "$root/.github/workflows/ci.yml")" \
	"$(sed -n 's/.*"Version": *"\(v[0-9.]*\)".*/\1/p' <<<"$vuln_json")"

if [ "$behind" -ne 0 ]; then
	echo "check-pins: update the pins listed above as behind" >&2
	exit 1
fi
