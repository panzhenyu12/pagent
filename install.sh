#!/bin/sh
# Build all three programs before replacing any executable on PATH.
set -eu
cd "$(dirname "$0")"
dest=${PAGENT_BIN_DIR:-"$HOME/.local/bin"}
mkdir -p ./bin "$dest"
go build -o ./bin/pagent ./cmd/cli
go build -o ./bin/demo-mcp-server ./cmd/demo-mcp-server
go build -o ./bin/rsi ./cmd/rsi

install_program() {
    tmp=$(mktemp "$dest/.pagent-install.XXXXXXXX")
    trap 'rm -f "$tmp"' EXIT
    install -m 755 "./bin/$1" "$tmp"
    mv -f "$tmp" "$dest/$2"
    trap - EXIT
    cmp "./bin/$1" "$dest/$2"
    printf 'Installed %s\n' "$dest/$2"
}

install_program pagent pagent
install_program demo-mcp-server demo-mcp-server
install_program rsi pagent-rsi
# Leave unrelated executables named rsi alone.
if [ ! -e "$dest/rsi" ] || go version -m "$dest/rsi" 2>/dev/null | grep -q 'path[[:space:]]github.com/panzhenyu12/pagent/cmd/rsi$'; then
    install_program rsi rsi
else
    printf '%s\n' "Kept existing $dest/rsi. Use pagent-rsi." >&2
fi
