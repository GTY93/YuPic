#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
if [ ! -e .env ]; then
 a=$(openssl rand -hex 18)
 u=$(openssl rand -hex 16)
 printf 'YP_ADMIN=%s\nYP_UPLOAD=%s\n' "$a" "$u" > .env
fi
mkdir -p data
chown 1000:1000 data
chmod 700 data
docker compose up -d --build
