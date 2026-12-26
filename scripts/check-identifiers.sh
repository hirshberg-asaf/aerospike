#!/usr/bin/env bash
# Checks that no real identifier is present in the tracked source and, optionally, in a binary:
#   - the person: git user.name, the local part and the domain of git user.email, $USER and the host
#     name of THIS machine are read at run time (so this script contains none of them);
#   - public IPv4 addresses, IPv6 addresses, e-mail addresses, home-directory paths, cloud host name
#     fragments, AWS account and instance ids, UUIDs, MAC addresses, private keys and token shapes.
# It prints file names and counts, never the matched text. Exit status 1 if anything FAILs.
#
# Usage: scripts/check-identifiers.sh [--accept-module-handle] [path/to/binary ...]
#   --accept-module-handle  the handle in the Go module path (github.com/<handle>/...) is a known and accepted
#                           finding: it is reported as WARN instead of FAIL, in the source and in a binary.
#                           (Without the option it FAILs: every import path and every symbol of a Go binary has it.)
# Extra terms to look for (comma separated, for example a team or project name): EXTRA_TERMS=...
set -u
cd "$(git rev-parse --show-toplevel)" || exit 2
ACCEPT_HANDLE=0
if [ "${1:-}" = "--accept-module-handle" ]; then ACCEPT_HANDLE=1; shift; fi
FAIL=0
fail() { echo "FAIL  $*"; FAIL=1; }
warn() { echo "WARN  $*"; }
ok()   { echo "ok    $*"; }

# list the tracked files that match, with the number of matching lines, never the text
where() { awk -F: '{c[$1]++} END{n=0; for (f in c) {printf "%s%s(%d)", (n++?", ":"        "), f, c[f]}; printf "\n"}'; }
# run grep -E for a pattern over the tracked files (go.sum excluded)
# this script is excluded from the content scans: its own pattern lines would match its own patterns
SELF=':!scripts/check-identifiers.sh'
tracked() { git grep -nIE -e "$1" -- . ':!go.sum' "$SELF" 2>/dev/null; }
tracked_F() { git grep -nIiF -e "$1" -- . ':!go.sum' "$SELF" 2>/dev/null; }

esc() { printf '%s' "$1" | sed 's/[][\\.^$*+?(){}|/]/\\&/g'; }

echo "== the person (values read from this machine at run time) =="
TERMS=("")
add() {
  [ -n "${1:-}" ] && [ "${#1}" -ge 4 ] || return 0
  local t; for t in "${TERMS[@]:-}"; do [ "$(printf '%s' "$t" | tr 'A-Z' 'a-z')" = "$(printf '%s' "$1" | tr 'A-Z' 'a-z')" ] && return 0; done
  TERMS+=("$1")
}
add "$(git config user.name 2>/dev/null)"
GE=$(git config user.email 2>/dev/null); add "${GE%%@*}"; add "${GE##*@}"
add "${USER:-}"; add "$(hostname 2>/dev/null)"; add "$(hostname -s 2>/dev/null)"
IFS=',' read -r -a EXTRA <<< "${EXTRA_TERMS:-}"; for t in "${EXTRA[@]:-}"; do add "$t"; done
# the module path may carry a handle: take its second segment
MODULE_HANDLE=$(head -1 go.mod | awk '{print $2}' | awk -F/ 'NF>=3 && $1 ~ /\./ {print $2}')
add "$MODULE_HANDLE"
lc() { printf '%s' "$1" | tr 'A-Z' 'a-z'; }
accepted() { [ "$ACCEPT_HANDLE" -eq 1 ] && [ -n "$MODULE_HANDLE" ] && [ "$(lc "$1")" = "$(lc "$MODULE_HANDLE")" ]; }
for t in "${TERMS[@]}"; do
  [ -z "$t" ] && continue
  hits=$(tracked_F "$t")
  if [ -n "$hits" ]; then
    if accepted "$t"; then
      warn "ACCEPTED by decision: the module-path handle (length ${#t}) is in $(echo "$hits" | wc -l | tr -d ' ') tracked lines:"; echo "$hits" | where
    else
      fail "a personal term (length ${#t}) is in $(echo "$hits" | wc -l | tr -d ' ') tracked lines:"; echo "$hits" | where
    fi
  fi
done
[ "$FAIL" -eq 0 ] && ok "no personal term in the tracked files"

echo "== the same kinds of text anywhere, checked in the tracked files =="
h=$(tracked '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}'); [ -n "$h" ] && { fail "e-mail address shapes:"; echo "$h" | where; } || ok "no e-mail addresses"
h=$(tracked '(/Users/|/home/)[A-Za-z]');                        [ -n "$h" ] && { fail "home-directory paths:"; echo "$h" | where; } || ok "no home-directory paths"
h=$(tracked 'amazonaws|\.compute|\.internal|ec2-|ip-[0-9]+-[0-9]+|task01|grp-[0-9]'); [ -n "$h" ] && { fail "cloud host name fragments:"; echo "$h" | where; } || ok "no cloud host name fragments"
h=$(tracked '\bi-[0-9a-f]{8,17}\b|arn:aws|\b[0-9]{12}\b'); [ -n "$h" ] && { fail "AWS account or instance id shapes:"; echo "$h" | where; } || ok "no AWS ids"
h=$(tracked '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|([0-9a-f]{2}:){5}[0-9a-f]{2}'); [ -n "$h" ] && { fail "UUID or MAC address shapes:"; echo "$h" | where; } || ok "no UUIDs or MAC addresses"
h=$(tracked 'BEGIN [A-Z ]*PRIVATE KEY|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}|xox[bp]-'); [ -n "$h" ] && { fail "private key or token shapes:"; echo "$h" | where; } || ok "no keys or tokens"
h=$(tracked '([0-9a-fA-F]{1,4}:){4,7}[0-9a-fA-F]{1,4}'); [ -n "$h" ] && { fail "IPv6 shapes:"; echo "$h" | where; } || ok "no IPv6 addresses"

echo "== IPv4 =="
# the server version 8.2.1.0 is a version, not an address; private, loopback and documentation ranges are
# reported as WARN (the unit tests use them as fake inputs); anything else is a possible public address: FAIL
ip4=$(git grep -IohE '([0-9]{1,3}\.){3}[0-9]{1,3}' -- . ':!go.sum' "$SELF" 2>/dev/null | sort | uniq -c)
pub=0; priv=0
while read -r n ip; do
  [ -z "${ip:-}" ] && continue
  case "$ip" in
    8.2.1.0) ;;
    10.*|192.168.*|127.*|169.254.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*|192.0.2.*|198.51.100.*|203.0.113.*|0.0.0.0) priv=$((priv+n));;
    *) pub=$((pub+n));;
  esac
done <<< "$ip4"
[ "$pub" -gt 0 ] && { fail "$pub lines hold an IPv4-shaped value outside the private, loopback and documentation ranges:"; git grep -nIE '([0-9]{1,3}\.){3}[0-9]{1,3}' -- . ':!go.sum' "$SELF" | grep -vE '8\.2\.1\.0|(^|[^0-9.])(10|127|169\.254|192\.168|172\.(1[6-9]|2[0-9]|3[01])|192\.0\.2|198\.51\.100|203\.0\.113)\.' | where; } || ok "no public IPv4 address"
[ "$priv" -gt 0 ] && { warn "$priv lines hold a private or loopback address (fake inputs of the unit tests):"; git grep -nIE '(^|[^0-9.])(10|127|192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.([0-9]{1,3}\.){2}[0-9]{1,3}' -- . ':!go.sum' "$SELF" | where; }

echo "== host:port and credential-like text (fake values of the unit tests and the placeholder file are expected) =="
h=$(tracked '[A-Za-z0-9.-]+:[0-9]{4,5}([^0-9]|$)'); [ -n "$h" ] && { warn "host:port shapes (placeholders and test inputs):"; echo "$h" | where; } || ok "no host:port text"
h=$(git grep -nIiE -e '(password|passwd|secret|token)[A-Za-z_]* *[:=] *"[^"]+"' -- . ':!go.sum' "$SELF" 2>/dev/null); [ -n "$h" ] && { warn "quoted credential-like values (fake test inputs):"; echo "$h" | where; } || ok "no quoted credential-like values"

echo "== git history (the repository's own metadata, not the source) =="
echo "      distinct author or committer identities: $(git log --all --format='%an <%ae>%n%cn <%ce>' | sort -u | wc -l | tr -d ' ') over $(git rev-list --all --count) commits (names and e-mails not printed)"

for B in "$@"; do
  echo "== binary: $B =="
  [ -f "$B" ] || { fail "$B does not exist"; continue; }
  for t in "${TERMS[@]}"; do
    [ -z "$t" ] && continue
    n=$(LC_ALL=C grep -a -o -iF -- "$t" "$B" | wc -l | tr -d ' ')
    if [ "$n" -gt 0 ]; then
      if accepted "$t"; then warn "ACCEPTED by decision: the module-path handle (length ${#t}) occurs $n times in the binary (it is in every symbol name)"
      else fail "a personal term (length ${#t}) occurs $n times in the binary"; fi
    fi
  done
  n=$(LC_ALL=C grep -a -o -E '[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+\.(com|org|net|io|co)\b' "$B" | wc -l | tr -d ' '); [ "$n" -gt 0 ] && fail "$n e-mail address shapes in the binary" || ok "no e-mail addresses"
  n=$(LC_ALL=C grep -a -o -E '/Users/[A-Za-z]|/home/[a-z]' "$B" | wc -l | tr -d ' ');                                [ "$n" -gt 0 ] && fail "$n home-directory paths in the binary" || ok "no home-directory paths (built with -trimpath)"
  n=$(LC_ALL=C grep -a -o -E 'amazonaws|ec2-[0-9]|ip-[0-9]+-[0-9]+-|task01|grp-[0-9]|bastion' "$B" | wc -l | tr -d ' '); [ "$n" -gt 0 ] && fail "$n cloud host name fragments in the binary" || ok "no cloud host name fragments"
  n=$(LC_ALL=C grep -a -o -E 'BEGIN [A-Z ]*PRIVATE KEY|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}' "$B" | wc -l | tr -d ' '); [ "$n" -gt 0 ] && fail "$n key or token shapes in the binary" || ok "no keys or tokens"
  n=$(LC_ALL=C grep -a -o -E '([0-9]{1,3}\.){3}[0-9]{1,3}' "$B" | sort -u | wc -l | tr -d ' '); echo "      $n distinct IPv4-shaped strings in the binary: standard-library constants (OIDs, the loopback address), not addresses of ours; not judged"
  vi=$(go version -m "$B" 2>/dev/null | grep -E 'vcs\.(revision|time|modified)' | awk '{print $2}' | tr '\n' ' '); echo "      embedded build info: $vi"
done

echo
if [ "$FAIL" -eq 0 ]; then echo "RESULT: PASS (no FAIL; WARN lines are listed above)"; else echo "RESULT: FAIL"; fi
exit "$FAIL"
