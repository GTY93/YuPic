#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
if [ ! -e .env ]; then
 a=$(openssl rand -hex 18)
 printf 'YP_ADMIN=%s\nYP_TRUSTED_PROXIES=127.0.0.1,::1\nYP_TRUST_CLOUDFLARE=0\n' "$a" > .env
fi
mkdir -p data
chown 1000:1000 data
chmod 700 data
docker compose up -d --build
