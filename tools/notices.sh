#!/bin/bash
# Generate notices for dependencies linked into the target executable.
set -euo pipefail
printf 'Go standard library (%s)\n' "$(go env GOVERSION)"
cat "$(go env GOROOT)/LICENSE"
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/rillgate | sed '/^$/d' | sort -u | while read -r name version dir; do
  test -f "$dir/LICENSE" || { echo "Missing LICENSE: $name" >&2;exit 1; }
  for f in "$dir"/LICENSE* "$dir"/NOTICE*; do
    test -f "$f" || continue
    printf '\n--- %s %s (%s) ---\n' "$name" "$version" "${f##*/}"
    cat "$f"
  done
done
