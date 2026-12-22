#!/bin/sh
set -eu

if [ $# -ne 1 ]; then
  echo "usage: $0 <directory>" >&2
  exit 2
fi

lock_file="$(dirname "$0")/../flake.lock"
revision=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["nodes"]["leanfran"]["locked"]["rev"])' "$lock_file")
if [ -z "$revision" ]; then
  echo "flake.lock names no revision of lean-leanfran" >&2
  exit 1
fi

mkdir -p "$1/src" "$1/bin"
cd "$1"
git -C src init --quiet
git -C src fetch --quiet --depth 1 https://github.com/conao3/lean-leanfran.git "$revision"
git -C src checkout --quiet FETCH_HEAD
(cd src && lake build leanfran)
ln -sf "$PWD/src/.lake/build/bin/leanfran" bin/leanfran
