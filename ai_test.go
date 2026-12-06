package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// The AI edit safeguards: relative moves are done in code, fields the user didn't mention stay put.

func TestShiftAndCheck(t *testing.T) {
	kw := time.FixedZone("AST", 3*3600)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, kw)                                 // Tue 10 Nov
	ev := Event{Title: "Dentist", Start: time.Date(2026, 11, 20, 15, 0, 0, 0, kw)} // Fri 20 Nov 15:00
	ev.End = ev.Start.Add(time.Hour)
	cases := []struct {
		text string
		want string // new start, "2006-01-02 15:04"
	}{
		{"push the dentist back by a week", "2026-11-27 15:00"},
		{"push it a week back", "2026-11-27 15:00"},
		{"push it by a week", "2026-11-27 15:00"},
		{"postpone dentist by 3 days", "2026-11-23 15:00"},
		{"delay it by 1 week", "2026-11-27 15:00"},
		{"move my back massage by 2 days", "2026-11-22 15:00"},
		{"move it by 2 days earlier", "2026-11-18 15:00"},
		{"move it up by 2 days", "2026-11-18 15:00"},
		{"bring it forward by 2 days", "2026-11-18 15:00"},
		{"move it 2 days earlier", "2026-11-18 15:00"},
		{"2 weeks later", "2026-12-04 15:00"},
		// the v2.1.1 report: "1 month from now" = 10 Dec at the event's usual time, not October
		{"move this to 1 month from now", "2026-12-10 15:00"},
		{"30 days from today", "2026-12-10 15:00"},
	}
	for _, c := range cases {
		d := Draft{Title: ev.Title, Start: ev.Start, End: ev.End}
		if err := shiftAndCheck(&d, ev, c.text, now); err != nil {
			t.Errorf("%q: unexpected error %v", c.text, err)
			continue
		}
		if got := d.Start.Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%q: start %s, want %s", c.text, got, c.want)
		}
		if d.End.Sub(d.Start) != time.Hour {
			t.Errorf("%q: length changed to %v", c.text, d.End.Sub(d.Start))
		}
	}
}

func TestShiftRefusesThePast(t *testing.T) {
	kw := time.FixedZone("AST", 3*3600)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, kw)
	ev := Event{Title: "Dentist", Start: time.Date(2026, 11, 12, 15, 0, 0, 0, kw)}
	ev.End = ev.Start.Add(time.Hour)
	d := Draft{Start: time.Date(2026, 10, 12, 15, 0, 0, 0, kw), End: time.Date(2026, 10, 12, 16, 0, 0, 0, kw)}
	if err := shiftAndCheck(&d, ev, "move it to the 12th", now); err == nil {
		t.Fatal("a silent move into the past should be refused")
	}
	// "push back" used to count as permission to go into the past
	d = Draft{Start: ev.Start, End: ev.End}
	if err := shiftAndCheck(&d, ev, "push it back by a week", now); err != nil || !d.Start.After(ev.Start) {
		t.Fatalf("push back should move later: %v %v", d.Start, err)
	}
}

func TestShiftAllDayKeepsWholeDays(t *testing.T) {
	// a zone with a DST change inside the move: the end must still be midnight
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata")
	}
	now := time.Date(2026, 10, 20, 9, 0, 0, 0, ny)
	ev := Event{Title: "Trip", AllDay: true, Start: time.Date(2026, 10, 31, 0, 0, 0, 0, ny)}
	ev.End = time.Date(2026, 11, 2, 0, 0, 0, 0, ny) // Sat–Sun, crosses the 1 Nov change (49 h)
	d := Draft{Start: ev.Start, End: ev.End, AllDay: true}
	if err := shiftAndCheck(&d, ev, "push it by a week", now); err != nil {
		t.Fatal(err)
	}
	if d.End.Hour() != 0 || d.End.Sub(d.Start) < 47*time.Hour {
		t.Errorf("all-day end %v (start %v)", d.End, d.Start)
	}
}

func TestGuardChanges(t *testing.T) {
	kw := time.FixedZone("AST", 3*3600)
	ev := Event{Title: "Gym", Location: "Home", Start: time.Date(2026, 11, 20, 7, 0, 0, 0, kw)}
	ev.End = ev.Start.Add(time.Hour)
	noisy := aiEvent{Title: "Workout", Location: "Work", Calendar: "Work", AllDay: true, Notes: "x", TimeZone: "Asia/Dubai",
		End: "2026-11-20T09:00:00+03:00", Repeat: aiRepeat{Freq: "monthly"}}

	g := guardChanges(ev, noisy, nil, "move gym to 8am")
	if g.Title != "" || g.Location != "" || g.Calendar != "" || g.AllDay || g.Notes != "" || g.TimeZone != "" || g.End != "" || g.Repeat.Freq != "keep" {
		t.Errorf("unmentioned fields should be dropped, got %+v", g)
	}
	g = guardChanges(ev, noisy, nil, "rename it to Workout and make it every week")
	if g.Title != "Workout" || g.Repeat.Freq != "monthly" {
		t.Errorf("mentioned fields should stay, got %+v", g)
	}
	// Arabic: "repeat it every week" and "change the name"
	g = guardChanges(ev, noisy, nil, "كرر النادي كل أسبوع")
	if g.Repeat.Freq != "monthly" {
		t.Errorf("Arabic repeat request was dropped: %+v", g.Repeat)
	}
	g = guardChanges(ev, noisy, nil, "غيّر الاسم إلى Workout")
	if g.Title != "Workout" {
		t.Errorf("Arabic rename was dropped: %q", g.Title)
	}
	g = guardChanges(ev, noisy, nil, "انقل النادي للساعة ٨")
	if g.Title != "" || g.Repeat.Freq != "keep" {
		t.Errorf("Arabic move shouldn't rename or repeat: %+v", g)
	}
}

func TestApplyChangesKeepsLength(t *testing.T) {
	kw := time.FixedZone("AST", 3*3600)
	ev := Event{Title: "Lunch", Start: time.Date(2026, 11, 20, 12, 0, 0, 0, kw), CalendarID: "c1"}
	ev.End = ev.Start.Add(90 * time.Minute)
	d, err := applyChanges(ev, aiEvent{Start: "2026-11-20T15:00:00+03:00", Repeat: aiRepeat{Freq: "keep"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "Lunch" || d.CalendarID != "c1" || d.SetRepeat || d.End.Sub(d.Start) != 90*time.Minute {
		t.Errorf("unexpected draft %+v", d)
	}
	if !d.Start.Equal(time.Date(2026, 11, 20, 15, 0, 0, 0, kw)) {
		t.Errorf("start %v", d.Start)
	}
}

func TestNewerVersionCases(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"2.2.0", "2.1.1", true},
		{"1.2.10", "1.2.9", true},
		{"2.1.1", "2.1.1", false},
		{"2.1", "2.1.0", false},
		{"2.0.9", "2.1.0", false},
		{"v3.0.0", "2.9.9", true},
	}
	for _, c := range cases {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestCompareVersionsPrerelease(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.3.0", "2.3.0-beta.2", 1},
		{"2.3.0-beta.2", "2.3.0-beta.1", 1},
		{"2.3.0-beta.10", "2.3.0-beta.9", 1},
		{"2.3.0-beta.1", "2.2.10", 1},
		{"2.2.10", "2.3.0-beta.1", -1},
		{"2.3.0-rc.1", "2.3.0-beta.5", 1},
		{"v2.3.0", "2.3.0", 0},
		{"2.2.10", "2.2.9", 1},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestMeantAsChange(t *testing.T) {
	kw := time.FixedZone("AST", 3*3600)
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, kw)
	past := Event{Title: "Test drive Geely car", Start: time.Date(2026, 11, 13, 8, 0, 0, 0, kw), End: time.Date(2026, 11, 13, 8, 30, 0, 0, kw)}
	future := Event{Title: "Dentist", Start: time.Date(2026, 11, 20, 15, 0, 0, 0, kw), End: time.Date(2026, 11, 20, 16, 0, 0, 0, kw)}
	cases := []struct {
		ev   Event
		text string
		want bool
	}{
		{past, "10:00 drive geely", false},            // the reported case: a new event
		{past, "move the test drive to 10:00", false}, // past event, not pointed back at → new event
		{past, "move this morning's test drive to sunday", true},
		{future, "10:00 dentist", false}, // no change words → new event
		{future, "move dentist to 5pm", true},
		{future, "push the dentist back by a week", true},
		{future, "cancel the dentist", true},
		{future, "انقل موعد الأسنان للساعة ٥", true},
	}
	for _, c := range cases {
		if got := meantAsChange(c.ev, c.text, now); got != c.want {
			t.Errorf("%q on %s: %v, want %v", c.text, c.ev.Title, got, c.want)
		}
	}
}

// v2.4.3 report: the AI said "add" but listed no event. Smart Cal asks once more before giving up.
func TestAskAIRetriesEmptyAdd(t *testing.T) {
	empty := `{"kind":"add","answer":"Residency expiry added","events":[],"target":-1,"refs":[],"changes":{"title":"","start":"","end":"","all_day":false,"location":"","notes":"","calendar":"","reminder_minutes":0,"repeat":{"freq":"none","interval":1,"weekdays":[],"until":"","count":0},"time_zone":""},"scope":"this","slot":{"title":"","duration_minutes":0,"from_date":"","to_date":"","earliest_hour":8,"latest_hour":20,"include_weekend":false},"todos":[]}`
	good := strings.Replace(empty, `"events":[]`, `"events":[{"title":"Ranoo residency expiry","start":"2029-11-26","end":"2029-11-27","all_day":true,"location":"","notes":"","calendar":"","reminder_minutes":43200,"repeat":{"freq":"none","interval":1,"weekdays":[],"until":"","count":0},"time_zone":""}]`, 1)
	inChanges := strings.Replace(empty, `"changes":{"title":"","start":""`, `"changes":{"title":"Ranoo residency expiry","start":"2029-11-26"`, 1)
	for name, replies := range map[string][]string{"retry": {empty, good}, "changes": {inChanges}} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reply := replies[min(calls, len(replies)-1)]
			calls++
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": reply}}}})
			w.Write(b)
		}))
		testAIBase = srv.URL
		res, err := askAI(context.Background(), &Config{OpenAIKey: "sk-or-test", OpenAIModel: "openai/gpt-4o-mini"},
			"the driver ranoos new residency expiry is on 26 nov 2029, remind me 30 days before and set the date for it", "", nil, nil)
		srv.Close()
		testAIBase = ""
		if err != nil || len(res.Drafts) != 1 || !res.Drafts[0].AllDay || res.Drafts[0].Start.Format("2006-01-02") != "2029-11-26" {
			t.Errorf("%s: %v %+v (calls %d)", name, err, res.Drafts, calls)
		}
	}
	if !emptyReply(aiReply{Kind: "add"}) || emptyReply(aiReply{Kind: "answer"}) {
		t.Error("emptyReply wrong")
	}
}

// v2.4.4 report: "11:30 Get small cup for Diana" typed at 14:52 landed today, in the past
func TestForwardIfPast(t *testing.T) {
	kw := time.FixedZone("AST", 3*3600)
	now := time.Date(2026, 12, 6, 14, 52, 0, 0, kw)
	at := func(day, h, m int) Draft {
		s := time.Date(2026, 12, day, h, m, 0, 0, kw)
		return Draft{Start: s, End: s.Add(time.Hour)}
	}
	cases := []struct {
		text string
		d    Draft
		want string
	}{
		{"11:30 Get small cup for Diana", at(6, 11, 30), "2026-12-07 11:30"}, // the report
		{"call mum 9am", at(6, 9, 0), "2026-12-07 09:00"},
		{"gym 6pm", at(6, 18, 0), "2026-12-06 18:00"},                    // still ahead today
		{"11:30 cup for Diana today", at(6, 11, 30), "2026-12-06 11:30"}, // said today: kept
		{"standup 9am sunday", at(6, 9, 0), "2026-12-06 09:00"},
		{"coffee this morning 10am", at(6, 10, 0), "2026-12-06 10:00"},
		{"lunch 6 dec 12:00", at(6, 12, 0), "2026-12-06 12:00"},
		{"قهوة اليوم ١١", at(6, 11, 0), "2026-12-06 11:00"},
	}
	for _, c := range cases {
		d := c.d
		forwardIfPast(&d, c.text, now)
		if got := d.Start.Format("2006-01-02 15:04"); got != c.want || d.End.Sub(d.Start) != time.Hour {
			t.Errorf("%q → %s, want %s", c.text, got, c.want)
		}
	}
}

// v2.5.1: update checks without GitHub's API (it answers 403 when a network's hourly allowance is used up)
func TestUpdatePagesHelpers(t *testing.T) {
	md := "# Changelog\n\n## v2.5.1\n\n- fix\n\n## v2.5.0 — a proper Mac app\n\n- big\n- more\n\n## v2.4.6\n\n- old\n"
	if got := changelogSection(md, "2.5.0"); got != "- big\n- more" {
		t.Errorf("section %q", got)
	}
	if got := changelogSection(md, "2.5.1"); got != "- fix" {
		t.Errorf("section %q", got)
	}
	feed := `<link rel="alternate" type="text/html" href="https://github.com/x/y/releases/tag/v2.6.0-beta.1"/>` +
		`<link rel="alternate" type="text/html" href="https://github.com/x/y/releases/tag/v2.5.0"/>`
	m := reFeedTag.FindAllStringSubmatch(feed, -1)
	if len(m) != 2 || m[0][1] != "2.6.0-beta.1" || m[1][1] != "2.5.0" {
		t.Errorf("feed tags %v", m)
	}
}

func TestTakeOverHelpers(t *testing.T) {
	dir := t.TempDir()
	app := dir + "/Smart Cal.app"
	os.MkdirAll(app+"/Contents/MacOS", 0o755)
	os.WriteFile(app+"/Contents/Info.plist", []byte("<dict>\n  <key>CFBundleShortVersionString</key><string>2.4.5</string>\n</dict>"), 0o644)
	if v := bundleVersion(app); v != "2.4.5" {
		t.Fatalf("bundleVersion = %q", v)
	}
	if v := bundleVersion(dir + "/missing.app"); v != "" {
		t.Fatalf("missing bundle gave %q", v)
	}
	if b := bundleOf(app + "/Contents/MacOS/PersonalCalendar"); b != app {
		t.Fatalf("bundleOf = %q", b)
	}
	if b := bundleOf("/usr/bin/true"); b != "" {
		t.Fatalf("bundleOf non-app = %q", b)
	}
	home := t.TempDir()
	os.MkdirAll(home+"/.Trash", 0o755)
	trash(app, "2.4.5", home)
	if _, err := os.Stat(home + "/.Trash/Smart Cal 2.4.5.app/Contents/Info.plist"); err != nil {
		t.Fatalf("not trashed: %v", err)
	}
}
