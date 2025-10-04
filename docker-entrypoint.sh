#!/bin/sh
set -e

# Make sure timezone is honored
export TZ="${TZ:-Europe/Amsterdam}"

case "$1" in
  server)
    # Start your web server
    exec ./app server
    ;;
  cron)
    # Ensure log file exists
    touch /var/log/cron.log
    # Start BusyBox crond in foreground, log to stdout
    exec crond -f -l 8 -L /dev/stdout
    ;;
  *)
    # Pass-through for custom commands
    exec "$@"
    ;;
esac