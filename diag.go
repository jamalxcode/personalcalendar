package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Recent problems (update checks, installs, calendar errors), kept in memory for "Copy diagnostics".
var (
	problemsMu sync.Mutex
	problems   []string
)

// noteProblem remembers a problem for the diagnostics report (the last 12).
func noteProblem(where string, err error) {
	if err == nil {
		return
	}
	problemsMu.Lock()
	defer problemsMu.Unlock()
	problems = append(problems, time.Now().Format("Jan 2 15:04")+" "+where+": "+err.Error())
	if len(problems) > 12 {
		problems = problems[len(problems)-12:]
	}
}

// Diagnostics is the "Copy diagnostics" report: everything useful for a problem report in one
// paste. It never includes API keys, event titles or other personal data.
func (s *CalService) Diagnostics() string {
	a := s.a
	var b strings.Builder
	line := func(k, v string) { fmt.Fprintf(&b, "%-16s %s\n", k+":", v) }
	b.WriteString("Smart Cal diagnostics\n")
	line("Version", version)
	if bundle, err := currentBundle(); err == nil {
		line("App", bundle)
	} else {
		line("App", err.Error())
	}
	osv, _ := exec.Command("sw_vers", "-productVersion").Output()
	line("macOS", strings.TrimSpace(string(osv))+" ("+runtime.GOARCH+")")
	line("Calendars", a.cal.Access())
	line("Reminders", a.cal.RemindersAccess())
	line("Notifications", map[bool]string{true: "allowed", false: "not allowed or not asked"}[a.notifOK])
	line("Menu bar item", map[bool]string{true: "hidden by macOS (menu bar full or behind the notch)", false: "visible"}[a.trayHidden])
	cfg := a.cfg
	prov, sent := effectiveModel(cfg.OpenAIKey, cfg.OpenAIModel)
	if cfg.OpenAIKey == "" {
		line("AI", "no key")
	} else {
		line("AI", sent+" via "+prov)
	}
	if cfg.BackupKey != "" {
		bp, bs := effectiveModel(cfg.BackupKey, cfg.BackupModel)
		line("Backup AI", bs+" via "+bp)
	}
	if st := lastAIStatus(); !st.At.IsZero() {
		if st.OK {
			line("Last AI call", st.At.Format("Jan 2 15:04")+" ok")
		} else {
			line("Last AI call", st.At.Format("Jan 2 15:04")+" failed: "+st.Reason)
		}
	}
	a.mu.Lock()
	upd := a.update
	a.mu.Unlock()
	if !upd.Checked.IsZero() {
		line("Update check", fmt.Sprintf("%s — latest %s", upd.Checked.Format("Jan 2 15:04"), upd.Latest))
	}
	line("Beta updates", fmt.Sprint(cfg.BetaUpdates))
	line("Look", fmt.Sprintf("layout %s, playful %v, glass %v, menu bar %s, icon %s, language %s, text %d%%",
		orDash(cfg.Layout), !cfg.NoPlayful, !cfg.NoGlass, orDash(cfg.MenuBarStyle), orDash(cfg.TrayIcon), orDash(cfg.Language), cfg.TextSize))
	line("Open at Login", fmt.Sprint(s.loginEnabled()))
	if _, err := os.Stat(configPath()); err != nil {
		line("Settings file", "missing ("+err.Error()+")")
	}
	problemsMu.Lock()
	ps := append([]string(nil), problems...)
	problemsMu.Unlock()
	if len(ps) == 0 {
		b.WriteString("Recent problems: none\n")
	} else {
		b.WriteString("Recent problems:\n")
		for _, p := range ps {
			b.WriteString("  " + p + "\n")
		}
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// CopyDiagnostics puts the report on the clipboard.
func (s *CalService) CopyDiagnostics() error {
	cmd := exec.Command("pbcopy")
	cmd.Stdin = strings.NewReader(s.Diagnostics())
	return cmd.Run()
}
