# Tiny test assertions. Source into a test script. Exit non-zero on first fail.
# shellcheck shell=bash
assert_eq() {
  if [ "$1" != "$2" ]; then echo "FAIL ($3): expected [$2] got [$1]"; exit 1; fi
  echo "ok: $3"
}
assert_contains() {
  case "$1" in *"$2"*) echo "ok: $3";; *) echo "FAIL ($3): [$1] missing [$2]"; exit 1;; esac
}
assert_not_contains() {
  case "$1" in *"$2"*) echo "FAIL ($3): [$1] unexpectedly has [$2]"; exit 1;; *) echo "ok: $3";; esac
}
