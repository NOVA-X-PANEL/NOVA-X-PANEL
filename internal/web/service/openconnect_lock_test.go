package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H2 regression: a locked OpenConnect user silently became unlocked
// after any entitlement resync, because ocpasswdSetFor rewrites the
// entry (the tool stores a fresh hash WITHOUT the lock marker) while
// ocpasswdSetLockedFor trusted its in-memory cache and skipped
// re-applying the lock. This test drives the exact call sequence the
// sync paths use, against a fake ocpasswd binary that faithfully
// mimics the real tool's file semantics (set = fresh unlocked entry,
// -l prefixes the hash with '!', -u strips it, -d removes the line).

const fakeOcpasswdScript = `#!/bin/bash
file=""
op="set"
name=""
while [ $# -gt 0 ]; do
  case "$1" in
    -c) file="$2"; shift 2 ;;
    -l) op="lock"; shift ;;
    -u) op="unlock"; shift ;;
    -d) op="delete"; shift ;;
    *) name="$1"; shift ;;
  esac
done
[ -n "$file" ] && [ -n "$name" ] || exit 1
touch "$file"
case "$op" in
  set)
    read -r pw1 || exit 1
    read -r _pw2 || true
    grep -v "^${name}:" "$file" > "$file.tmp" || true
    mv "$file.tmp" "$file"
    echo "${name}:pw:${pw1}" >> "$file"
    ;;
  lock)
    grep -q "^${name}:" "$file" || exit 1
    awk -F: -v n="$name" 'BEGIN{OFS=":"} $1==n && $2 !~ /^!/ {$2="!"$2} {print}' "$file" > "$file.tmp" && mv "$file.tmp" "$file"
    ;;
  unlock)
    grep -q "^${name}:" "$file" || exit 1
    awk -F: -v n="$name" 'BEGIN{OFS=":"} $1==n {sub(/^!/,"",$2)} {print}' "$file" > "$file.tmp" && mv "$file.tmp" "$file"
    ;;
  delete)
    grep -q "^${name}:" "$file" || exit 1
    grep -v "^${name}:" "$file" > "$file.tmp" || true
    mv "$file.tmp" "$file"
    ;;
esac
exit 0
`

func installFakeOcpasswd(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	path := filepath.Join(binDir, "ocpasswd")
	if err := os.WriteFile(path, []byte(fakeOcpasswdScript), 0755); err != nil {
		t.Fatalf("write fake ocpasswd: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func isolateOcLockCache(t *testing.T) {
	t.Helper()
	ocLockMu.Lock()
	saved := ocLockState
	ocLockState = map[string]bool{}
	ocLockMu.Unlock()
	t.Cleanup(func() {
		ocLockMu.Lock()
		ocLockState = saved
		ocLockMu.Unlock()
	})
}

func ocEntryLocked(t *testing.T, passwdPath, name string) bool {
	t.Helper()
	data, err := os.ReadFile(passwdPath)
	if err != nil {
		t.Fatalf("read ocpasswd file: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 && parts[0] == name {
			return strings.HasPrefix(parts[1], "!")
		}
	}
	t.Fatalf("user %s not found in ocpasswd file:\n%s", name, data)
	return false
}

func TestOpenConnectLockSurvivesOcpasswdRewrite(t *testing.T) {
	installFakeOcpasswd(t)
	isolateOcLockCache(t)

	svc := &OpenConnectService{}
	rt := ocRuntime{PasswdPath: filepath.Join(t.TempDir(), "ocpasswd")}

	// Create the entry and lock the user (disabled / over quota).
	if err := svc.ocpasswdSetFor(rt, "alice", "pw1"); err != nil {
		t.Fatalf("set alice: %v", err)
	}
	if ocEntryLocked(t, rt.PasswdPath, "alice") {
		t.Fatal("a freshly written entry must start unlocked")
	}
	if err := svc.ocpasswdSetLockedFor(rt, "alice", true); err != nil {
		t.Fatalf("lock alice: %v", err)
	}
	if !ocEntryLocked(t, rt.PasswdPath, "alice") {
		t.Fatal("alice must be locked after ocpasswdSetLockedFor(true)")
	}

	// THE AUDIT SCENARIO: an entitlement resync (or settings save)
	// rewrites the entry via ocpasswdSetFor — which clears the lock
	// marker in the file — and then re-applies the desired lock state.
	// With the stale cache the second call was a no-op and alice could
	// authenticate again while the panel showed her locked.
	if err := svc.ocpasswdSetFor(rt, "alice", "pw2"); err != nil {
		t.Fatalf("rewrite alice: %v", err)
	}
	if ocEntryLocked(t, rt.PasswdPath, "alice") {
		t.Fatal("the rewrite itself must clear the lock marker (real ocpasswd behaviour)")
	}
	if err := svc.ocpasswdSetLockedFor(rt, "alice", true); err != nil {
		t.Fatalf("re-lock alice: %v", err)
	}
	if !ocEntryLocked(t, rt.PasswdPath, "alice") {
		t.Fatal("lock was lost after an ocpasswd rewrite: the lock cache was not invalidated")
	}

	// The unlock direction must survive the same dance.
	if err := svc.ocpasswdSetLockedFor(rt, "alice", false); err != nil {
		t.Fatalf("unlock alice: %v", err)
	}
	if ocEntryLocked(t, rt.PasswdPath, "alice") {
		t.Fatal("alice must be unlocked after ocpasswdSetLockedFor(false)")
	}
	if err := svc.ocpasswdSetFor(rt, "alice", "pw3"); err != nil {
		t.Fatalf("rewrite alice (2): %v", err)
	}
	if err := svc.ocpasswdSetLockedFor(rt, "alice", false); err != nil {
		t.Fatalf("re-apply unlock: %v", err)
	}
	if ocEntryLocked(t, rt.PasswdPath, "alice") {
		t.Fatal("alice must remain unlocked after rewrite + SetLocked(false)")
	}

	// The mechanism, pinned directly: a successful rewrite drops the
	// cached lock state for the entry.
	if err := svc.ocpasswdSetLockedFor(rt, "alice", true); err != nil {
		t.Fatalf("lock alice (2): %v", err)
	}
	if err := svc.ocpasswdSetFor(rt, "alice", "pw4"); err != nil {
		t.Fatalf("rewrite alice (3): %v", err)
	}
	ocLockMu.Lock()
	_, cached := ocLockState[rt.PasswdPath+"|alice"]
	ocLockMu.Unlock()
	if cached {
		t.Fatal("ocpasswdSetFor must invalidate the cached lock state for the rewritten entry")
	}
}
