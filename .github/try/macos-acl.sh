#!/usr/bin/env bash
# Breaks the ACL code in one place at a time and expects a test to notice.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)/internal/tools"
survived=0
output="$(mktemp)"
trap 'rm -f "$output"' EXIT
try() { # name, file, old text, new text
  OLD="$3" NEW="$4" perl -0pi -e '$n = s/\Q$ENV{OLD}\E/$ENV{NEW}/; END { exit($n == 1 ? 0 : 3) }' "$2" || { echo "NOT APPLIED $1"; survived=1; return; }
  if [ "${VET_ONLY:-}" ]; then
    GOOS=darwin go vet . && echo "compiles: $1"
  elif go test -count=1 -run 'ACL|Attributes|Overwrite' . >"$output" 2>&1; then
    echo "SURVIVED $1"; survived=1
  elif grep -q '^--- FAIL' "$output"; then
    echo "detected $1: $(grep -o '^--- FAIL: [A-Za-z]*' "$output" | sort -u | tr '\n' ' ')"
  else
    echo "NO TEST RESULT $1"; tail -5 "$output"; survived=1
  fi
  git checkout -q -- "$2"
}
try "ACL not carried" file_commit_security_unix.go 'return applyFileACL(fd, security.acl)' 'return nil'
try "inherited ACL kept until the end" file_commit_security_darwin.go 'return applyFileACL(fd, nil)' 'return nil'
try "side file reopened for writing only" file_commit_acl_darwin.go 'os.O_RDONLY|unix.O_NOFOLLOW' 'os.O_WRONLY|unix.O_NOFOLLOW'
try "side file reopened for reading only" file_commit_acl_darwin.go 'os.O_WRONLY|unix.O_NOFOLLOW' 'os.O_RDONLY|unix.O_NOFOLLOW'
try "ACL not taken off a side file" file_commit_acl_darwin.go 'return applyFileACL(int(file.Fd()), nil)' 'return errors.ErrUnsupported'
exit $survived
