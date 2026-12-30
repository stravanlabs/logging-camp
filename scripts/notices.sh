#!/bin/sh
# Writes THIRD_PARTY_NOTICES.txt: the licenses of Go and of every library
# compiled into the loggingcamp binary. Those licenses require their notices
# to ship with every copy of the binary, so release archives and the Docker
# image include this file. CI fails when it's out of date; run `make notices`
# after changing dependencies.
set -eu

out=${1:-THIRD_PARTY_NOTICES.txt}
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT

# List what a Linux release build links in, whatever machine this runs on.
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0

rule='================================================================================'

section() { # title, directory
	echo "$rule"
	echo "$1"
	echo "$rule"
	found=no
	for f in $(ls "$2" | grep -i -E '^(licen[cs]e|copying|notice|patents)' | sort); do
		[ -f "$2/$f" ] || continue
		found=yes
		echo
		echo "--- $f"
		echo
		cat "$2/$f"
	done
	if [ "$found" = no ]; then
		echo "no license file found for $1" >&2
		exit 1
	fi
	echo
}

{
	echo "Logging Camp includes the open-source software below. Each part is"
	echo "listed with its license and notices."
	echo
	# Some Go installs, such as Linux distribution packages, move these files
	# out of GOROOT, so a copy from the pinned Go release lives here.
	section "Go (standard library and runtime)" "$(dirname "$0")/go-license"
	go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/loggingcamp |
		sort -u |
		while read -r path version dir; do
			section "$path $version" "$dir"
		done
} >"$tmp"

mv "$tmp" "$out"
trap - EXIT
