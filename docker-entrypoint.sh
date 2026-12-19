#!/bin/sh
# KoalaBye container entrypoint.
#
# The application runs as the unprivileged user "koalabye" (UID/GID 100:101).
# Existing deployments may have a /data volume (or database file) owned by a
# different UID from an older image or a host bind mount. When this script
# starts as root it repairs the ownership of the data locations, then drops
# privileges with su-exec and execs the application so signals reach it.
set -eu

APP_USER="koalabye"
APP_GROUP="koalabye"

fix_ownership() {
	dir="$1"
	[ -n "$dir" ] || return 0
	mkdir -p "$dir" 2>/dev/null || true
	[ -d "$dir" ] || return 0
	chown -R "$APP_USER:$APP_GROUP" "$dir" 2>/dev/null || true
}

if [ "$(id -u)" = "0" ]; then
	fix_ownership /data
	if [ -n "${KOALABYE_DATABASE_PATH:-}" ]; then
		case "$KOALABYE_DATABASE_PATH" in
		/*) db_path="$KOALABYE_DATABASE_PATH" ;;
		*) db_path="$(pwd)/$KOALABYE_DATABASE_PATH" ;;
		esac
		db_dir="$(dirname "$db_path")"
		case "$db_dir" in
		/ | /bin | /sbin | /usr | /etc | /lib | /app) ;;
		*) fix_ownership "$db_dir" ;;
		esac
	fi
	exec su-exec "$APP_USER:$APP_GROUP" /usr/local/bin/koalabye "$@"
fi

exec /usr/local/bin/koalabye "$@"
