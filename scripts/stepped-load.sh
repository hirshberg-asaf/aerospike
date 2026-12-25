#!/usr/bin/env bash
# Stepped open-loop load of about 10 minutes against the 10M-user data set, for watching in Grafana.
#
# Runs `recsvc bench --op mixed` three times in a row at 1.5x, 1.75x and 2.0x the customer's peak
# (read with tags 10,000/s, add_view 15,000/s, set_pref 1,000/s at 1.0x), 200 s measured per step.
# The create and delete streams are left out on purpose: they need a cleanup, and without them
# pressing Ctrl-C at any moment leaves nothing behind.
#
# It stops at the first step that fails (a stream under 95% of its rate, or more than 1% errors).
# Dropped slots print a WARNING but do not stop it: watch for them yourself.
#
# Usage (from the directory with the binary and .env):   bash stepped-load.sh
# Settings (environment variables): STEPS, STEP_SECONDS, WARMUP, USERS, ACTIVE, ITEMS, BIN, ENV_FILE, LOG
set -u -o pipefail

BIN=${BIN:-./recsvc-linux-amd64}
ENV_FILE=${ENV_FILE:-.env}
STEPS=${STEPS:-"1.5 1.75 2.0"}
STEP_SECONDS=${STEP_SECONDS:-200}
WARMUP=${WARMUP:-10s}
USERS=${USERS:-10000000}
ACTIVE=${ACTIVE:-1000000}
ITEMS=${ITEMS:-2000000}
LOG=${LOG:-loadtest-$(date -u +%Y%m%dT%H%M%SZ).log}

[ -x "$BIN" ] || { echo "error: $BIN is not executable (chmod +x it)"; exit 2; }
set -a; [ -f "$ENV_FILE" ] && . "$ENV_FILE"; set +a
[ -n "${AS_SEEDS:-}" ] || { echo "error: AS_SEEDS is not set (no $ENV_FILE?)"; exit 2; }

now() { date -u +%H:%M:%SZ; }
say() { echo "$*" | tee -a "$LOG"; }

INTERRUPTED=0
trap 'INTERRUPTED=1; say "!!! interrupted at $(now)"' INT

say "stepped load: steps [$STEPS], ${STEP_SECONDS}s measured + ${WARMUP} warmup each, users=$USERS active=$ACTIVE items=$ITEMS"
say "planned (requests per second): "
for s in $STEPS; do
  awk -v s="$s" 'BEGIN { printf "  scale %-5s read %6.0f  add_view %6.0f  set_pref %5.0f  (total %6.0f/s)\n", s, 10000*s, 15000*s, 1000*s, 26000*s }' | tee -a "$LOG"
done
say "log file: $LOG   (all times UTC)"
say "baseline:"
"$BIN" stats 2>&1 | tee -a "$LOG"

FAILED=""
for s in $STEPS; do
  [ "$INTERRUPTED" -eq 1 ] && break
  say ""
  say "=== STEP scale $s starts $(now): warmup until about +${WARMUP}, then ${STEP_SECONDS}s measured ==="
  "$BIN" bench --op mixed --users "$USERS" --active-users "$ACTIVE" --items "$ITEMS" \
      --duration "${STEP_SECONDS}s" --warmup "$WARMUP" --scale "$s" 2>&1 | tee -a "$LOG"
  rc=${PIPESTATUS[0]}
  say "=== STEP scale $s ended $(now), exit status $rc ==="
  if [ "$rc" -ne 0 ] && [ "$INTERRUPTED" -eq 0 ]; then
    FAILED=$s
    say "!!! STOPPED: the step at scale $s failed (a stream below 95% of its rate, or more than 1% errors). Higher steps are NOT run."
    break
  fi
done

say ""
say "=== after: $(now) ==="
"$BIN" verify --users "$USERS" --sample 5000 2>&1 | tee -a "$LOG"
"$BIN" stats 2>&1 | tee -a "$LOG"
if [ -n "$FAILED" ]; then say "RESULT: stopped at scale $FAILED"; exit 1; fi
if [ "$INTERRUPTED" -eq 1 ]; then say "RESULT: interrupted"; exit 130; fi
say "RESULT: all steps passed"
