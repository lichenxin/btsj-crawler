#!/bin/sh
set -e

if [ -n "$BTSJ_DB" ]; then
  DB="$BTSJ_DB"
  OUT="${BTSJ_OUT:-$(dirname "$DB")}"
elif [ -d /data ]; then
  if [ ! -f /data/data.db ]; then
    cp /app/data.db /data/data.db
  fi
  DB="/data/data.db"
  OUT="${BTSJ_OUT:-/data}"
else
  DB="/app/data.db"
  OUT="${BTSJ_OUT:-/app/output}"
fi

mkdir -p "$OUT" "$OUT/torrents"

exec /app/btsj-crawler httpd \
  --db "$DB" \
  --out "$OUT" \
  --torrent-dir "$OUT/torrents" \
  --addr "0.0.0.0:${PORT:-8080}"
