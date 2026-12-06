package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// takeOver runs before anything else when a downloaded copy is opened by hand:
//   - an older Smart Cal still running is stopped, otherwise "only one copy at a time" hands
//     the launch to it and you keep seeing the old version;
//   - an older copy in Applications ("Smart Cal.app" or the old "Personal Calendar.app") goes
//     to the Trash and this copy takes its place, so the Dock, Spotlight and the login item
//     open the new one.
//
// It reports whether this copy moved, so the login item can be pointed at the new place.
func takeOver() (moved bool) {
	self, err := currentBundle()
	if err != nil || version == "0.0.0" {
		return false
	}
	stopOlderCopies(self)

	target := installTarget(self)
	if target == "" || target == self {
		return false
	}
	home, _ := os.UserHomeDir()
	for _, old := range []string{target, filepath.Join(filepath.Dir(target), "Personal Calendar.app")} {
		if old == self {
			continue
		}
		if v := bundleVersion(old); v != "" && newerVersion(version, v) {
			trash(old, v, home)
		}
	}
	if _, err := os.Stat(target); err == nil {
		return false // couldn't clear the way; leave everything as it is
	}
	if os.Rename(self, target) == nil {
		return true // a running app can be moved on macOS
	}
	// another disk, or macOS runs this copy from a read-only place (App Translocation): copy it
	if out, err := exec.Command("ditto", self, target).CombinedOutput(); err != nil {
		log.Printf("takeover: copy to %s failed: %s", target, strings.TrimSpace(string(out)))
		os.RemoveAll(target)
		return false
	}
	exec.Command("xattr", "-dr", "com.apple.quarantine", target).Run()
	cmd := exec.Command("/bin/bash", "-c", "sleep 1; open "+shq(target))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		os.Exit(0) // the installed copy starts in a second
	}
	return false
}

// installTarget is where this copy belongs: "Smart Cal.app" next to itself when it's already in
// an Applications folder, otherwise the Applications folder holding an older copy.
func installTarget(self string) string {
	home, _ := os.UserHomeDir()
	apps := []string{"/Applications", filepath.Join(home, "Applications")}
	dir := filepath.Dir(self)
	for _, a := range apps {
		if dir == a {
			return filepath.Join(a, appBundleName)
		}
	}
	for _, a := range apps {
		for _, name := range []string{appBundleName, "Personal Calendar.app"} {
			if v := bundleVersion(filepath.Join(a, name)); v != "" && newerVersion(version, v) {
				return filepath.Join(a, appBundleName)
			}
		}
	}
	return ""
}

// stopOlderCopies quits other running copies of an older version (newer or equal ones are left;
// the single-instance handoff then shows theirs).
func stopOlderCopies(self string) {
	out, _ := exec.Command("pgrep", "-x", "PersonalCalendar").Output()
	for _, f := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(f)
		if err != nil || pid == os.Getpid() {
			continue
		}
		path, _ := exec.Command("ps", "-o", "comm=", "-p", f).Output()
		b := bundleOf(strings.TrimSpace(string(path)))
		if b == "" || b == self {
			continue
		}
		v := bundleVersion(b)
		if v == "" || !newerVersion(version, v) {
			continue
		}
		log.Printf("takeover: quitting Smart Cal %s (pid %d)", v, pid)
		syscall.Kill(pid, syscall.SIGTERM)
		for i := 0; i < 30 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			syscall.Kill(pid, syscall.SIGKILL)
			time.Sleep(300 * time.Millisecond)
		}
	}
}

// bundleOf turns …/X.app/Contents/MacOS/PersonalCalendar into …/X.app ("" if it isn't one).
func bundleOf(exe string) string {
	b := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	if !strings.HasSuffix(b, ".app") {
		return ""
	}
	return b
}

var rePlistVersion = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>([^<]+)</string>`)

// bundleVersion reads an app bundle's version from its Info.plist ("" if it can't).
func bundleVersion(bundle string) string {
	b, err := os.ReadFile(filepath.Join(bundle, "Contents", "Info.plist"))
	if err != nil {
		return ""
	}
	if m := rePlistVersion.FindSubmatch(b); m != nil {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

// trash moves an old copy to the Trash (so it can be got back), or deletes it if that fails.
func trash(path, v, home string) {
	base := strings.TrimSuffix(filepath.Base(path), ".app")
	dst := filepath.Join(home, ".Trash", fmt.Sprintf("%s %s.app", base, v))
	for i := 2; ; i++ {
		if _, err := os.Stat(dst); err != nil {
			break
		}
		dst = filepath.Join(home, ".Trash", fmt.Sprintf("%s %s (%d).app", base, v, i))
	}
	if os.Rename(path, dst) != nil {
		os.RemoveAll(path)
	}
}
