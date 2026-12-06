package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Draft is an event the AI parsed from free text, waiting to be added (or an edited version of one).
type Draft struct {
	Title           string    `json:"title"`
	Start           time.Time `json:"start"`
	End             time.Time `json:"end"`
	AllDay          bool      `json:"allDay"`
	Location        string    `json:"location"`
	Notes           string    `json:"notes"`
	CalendarID      string    `json:"calendarId"`
	ReminderMinutes int       `json:"reminderMinutes"` // explicit "remind me N min before"
	Alarm           string    `json:"alarm"`           // "" default/keep | none | minutes | dayBefore9 | sameDay9
	Repeat          Repeat    `json:"repeat"`
	SetRepeat       bool      `json:"setRepeat"` // update: apply Repeat (otherwise recurrence is left alone)
	TimeZone        string    `json:"timeZone"`  // IANA, "" = local
	RepeatText      string    `json:"repeatText"`
}

// TodoDraft is a to-do the AI wants to create.
type TodoDraft struct {
	Title   string     `json:"title"`
	Notes   string     `json:"notes"`
	Due     *time.Time `json:"due"`
	HasTime bool       `json:"hasTime"`
}

// AskResult is what one input typed (or pasted) in the AI box turns into.
type AskResult struct {
	Kind      string      `json:"kind"`   // add | answer | update | delete | slots | todo
	Answer    string      `json:"answer"` // for answer (and a one-line summary for the others)
	Drafts    []Draft     `json:"drafts"` // add
	Clashes   [][]Event   `json:"clashes"`
	Target    *Event      `json:"target"` // update / delete
	Draft     *Draft      `json:"draft"`  // update: the event after the change
	AllFuture bool        `json:"allFuture"`
	Refs      []Event     `json:"refs"`  // answer: events the answer is about
	Slots     []Draft     `json:"slots"` // slots: free times that can be booked
	Todos     []TodoDraft `json:"todos"`
	Offline   bool        `json:"offline"` // parsed without AI
	Note      string      `json:"note"`    // how it was answered when something went wrong (shown above the result)
	slotReq   *aiSlot
}

type aiRepeat struct {
	Freq     string `json:"freq"`
	Interval int    `json:"interval"`
	Weekdays []int  `json:"weekdays"`
	Until    string `json:"until"`
	Count    int    `json:"count"`
}

type aiEvent struct {
	Title           string   `json:"title"`
	Start           string   `json:"start"`
	End             string   `json:"end"`
	AllDay          bool     `json:"all_day"`
	Location        string   `json:"location"`
	Notes           string   `json:"notes"`
	Calendar        string   `json:"calendar"`
	ReminderMinutes int      `json:"reminder_minutes"`
	Repeat          aiRepeat `json:"repeat"`
	TimeZone        string   `json:"time_zone"`
}

type aiSlot struct {
	Title          string `json:"title"`
	Minutes        int    `json:"duration_minutes"`
	From           string `json:"from_date"`
	To             string `json:"to_date"`
	Earliest       int    `json:"earliest_hour"`
	Latest         int    `json:"latest_hour"`
	IncludeWeekend bool   `json:"include_weekend"`
}

type aiTodo struct {
	Title   string `json:"title"`
	Due     string `json:"due"`
	HasTime bool   `json:"has_time"`
	Notes   string `json:"notes"`
}

type aiReply struct {
	Kind    string    `json:"kind"`
	Answer  string    `json:"answer"`
	Events  []aiEvent `json:"events"`
	Target  int       `json:"target"`
	Refs    []int     `json:"refs"`
	Changes aiEvent   `json:"changes"`
	Scope   string    `json:"scope"`
	Slot    aiSlot    `json:"slot"`
	Todos   []aiTodo  `json:"todos"`
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func integer(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func obj(props map[string]any) map[string]any {
	req := make([]string, 0, len(props))
	for k := range props {
		req = append(req, k)
	}
	return map[string]any{"type": "object", "properties": props, "required": req, "additionalProperties": false}
}

var repeatSchema = obj(map[string]any{
	"freq": map[string]any{"type": "string", "enum": []string{"none", "daily", "weekly", "monthly", "yearly", "keep"},
		"description": "none = one-off. For changes: keep = leave the repetition as it is"},
	"interval": integer("Every N days/weeks/… (1 = every)"),
	"weekdays": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Weekly only: 0=Sun … 6=Sat; empty = same weekday as the start"},
	"until":    str("YYYY-MM-DD last day, or empty"),
	"count":    integer("Number of occurrences, or 0"),
})

func eventSchema() map[string]any {
	return obj(map[string]any{
		"title":            str("Short, clean event title (no date/time words). For changes: new title or empty to keep"),
		"start":            str("RFC3339 with the user's local offset, e.g. 2026-11-08T13:00:00+03:00. All-day: YYYY-MM-DD. For changes: empty to keep"),
		"end":              str("RFC3339 local. All-day: YYYY-MM-DD of the day AFTER the last day. For changes: empty to keep"),
		"all_day":          map[string]any{"type": "boolean"},
		"location":         str("Place, or empty string"),
		"notes":            str("Extra details (booking refs, links), or empty string"),
		"calendar":         str("Exact name of one of the user's calendars if named or clearly implied, else empty"),
		"reminder_minutes": integer("Minutes before start for a reminder if asked (\"remind me 2 days before\" = 2880), else 0"),
		"repeat":           repeatSchema,
		"time_zone":        str("IANA zone if the user named another city/zone for the time (e.g. Asia/Dubai for '3pm Dubai time'), else empty"),
	})
}

var askSchema = obj(map[string]any{
	"kind": map[string]any{"type": "string", "enum": []string{"add", "answer", "update", "delete", "slots", "todo"},
		"description": "add = create events; answer = question about the schedule; update/delete = change/remove one existing event; slots = find free time; todo = a task/reminder without a set meeting time"},
	"answer":  str("For answer: short, direct reply. Otherwise: a one-line summary of what will happen"),
	"events":  map[string]any{"type": "array", "items": eventSchema(), "description": "add: the new events. Otherwise empty"},
	"target":  integer("update/delete: the [n] number of the existing event, else -1"),
	"refs":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "answer: [n] numbers of events mentioned (max 8)"},
	"changes": eventSchema(),
	"scope": map[string]any{"type": "string", "enum": []string{"this", "future"},
		"description": "update/delete of a repeating event: 'future' if the user means all/every/from now on, else 'this'"},
	"slot": obj(map[string]any{
		"title":            str("What the time is for, e.g. Gym"),
		"duration_minutes": integer("Length needed"),
		"from_date":        str("YYYY-MM-DD first day to search"),
		"to_date":          str("YYYY-MM-DD last day to search"),
		"earliest_hour":    integer("Earliest start hour 0-23 (default 8)"),
		"latest_hour":      integer("Latest end hour 1-24 (default 20)"),
		"include_weekend":  map[string]any{"type": "boolean"},
	}),
	"todos": map[string]any{"type": "array", "items": obj(map[string]any{
		"title":    str("The task, short"),
		"due":      str("YYYY-MM-DD, or RFC3339 local if a time was given, or empty"),
		"has_time": map[string]any{"type": "boolean"},
		"notes":    str("Details or empty"),
	}), "description": "todo: the tasks. Otherwise empty"},
})

// askAI routes one input (typed, pasted text, or a screenshot): add events, answer a question,
// change/delete an existing event, find free time, or create to-dos.
// known is the list of nearby events the model may refer to by index.
func askAI(ctx context.Context, cfg *Config, text, imageB64 string, cals []CalendarInfo, known []Event) (AskResult, error) {
	if !hasAI(cfg) {
		return AskResult{}, errNoKey
	}
	now := time.Now()
	var names []string
	for _, c := range cals {
		if c.Writable {
			names = append(names, c.Name)
		}
	}
	timeFmt := "3:04 PM"
	if cfg.is24h() {
		timeFmt = "15:04"
	}
	var list strings.Builder
	for i, e := range known {
		when := e.Start.Format("Mon 2 Jan")
		if e.AllDay {
			when += " (all day)"
		} else {
			when += " " + e.Start.Format(timeFmt) + "–" + e.End.Format(timeFmt)
		}
		fmt.Fprintf(&list, "[%d] %s | %s | %s", i, when, e.Title, e.Calendar)
		if e.Location != "" {
			fmt.Fprintf(&list, " | at %s", e.Location)
		}
		if e.Recurring {
			list.WriteString(" | repeats")
		}
		if e.Holiday {
			list.WriteString(" | holiday")
		}
		list.WriteString("\n")
	}
	sys := fmt.Sprintf(`You are the assistant inside a Fantastical-style calendar app.
Now is %s (%s), timezone %s (UTC%s). Interpret relative dates ("tomorrow", "next Tue", "this weekend") from now.

Decide what the user wants:
- "add": new event(s). Default duration 1 hour; a bare number after the event words ("catch up with Miteb 60", "gym 90") is its length in minutes — never part of the title; a time with no date = its next occurrence (TOMORROW if that time has already passed today — compare with now); a weekday = the next upcoming one; no time = all-day; "at/@ <place>" = location; several events → several items.
  Repeats: "every Monday", "daily", "every 2 weeks", "on the 1st of every month", "every weekday until June", "for 10 weeks" → fill repeat (weekly + weekdays for specific days). Otherwise repeat.freq = "none".
  Deadlines and expiry dates ("my residency expires on 26 Nov 2029", "passport renewal due 3 March", "set the date for it") are events: all-day on that date, a short title without the instruction words ("Ranoo residency expiry"). "Remind me N minutes/hours/days/weeks before" → reminder_minutes (30 days = 43200). A reminder request alone doesn't make it a to-do when there is a date to put in the calendar.
  Time zones: "3pm Dubai time" → set time_zone (e.g. Asia/Dubai) and give start/end converted to the user's local offset.
- If the input is PASTED content (an email, chat message, ticket, invitation, school letter) or a SCREENSHOT/photo: extract every event in it with exact dates, times and places. Flights: one event per flight, title like "✈ KU 101 KWI→DXB", start/end at departure/arrival converted to local offset, time_zone = departure airport's zone, location = departure airport, booking reference and seat in notes. Ignore marketing and boilerplate. If it contains tasks rather than events, use "todo".
- "answer": a question about their schedule. Answer briefly from the event list below; list items with times; say plainly when something isn't there. Put the [n] of mentioned events in refs.
- "update": change ONE existing event — ONLY when the user clearly asks to change it ("move dentist to 5pm", "reschedule", "change", "push", "postpone", "cancel", "make gym 7am every week"). A line that is just a time and a title ("10:00 drive geely", "gym 7pm") is a NEW event ("add"), even if a similar event exists. Never change an event that has already ended unless the user says so ("move yesterday's …"). target = its [n]; in changes fill only what changes (empty strings / repeat.freq "keep" for the rest). Keep the duration when moving unless told otherwise; give start and end. scope = "future" for "every/all/from now on" on repeating events.
- "delete": remove ONE existing event; scope as above.
- "slots": "find an hour for the gym this week", "when can I fit a 2h meeting tomorrow?" → fill slot (dates, duration, hours; include_weekend only if asked or the request is about the weekend). Do NOT invent the free times yourself — the app computes them.
- "todo": tasks/reminders without a meeting: "remind me to call the bank tomorrow", "buy milk", "renew passport by Friday". Fill todos (due date if given; has_time only if a time was said).
If ambiguous between several events, use "answer" to ask which one.

The user's weekend is %s; their week starts on %s. Always use the offset %s in times. Writable calendars: %s.
%s

The user's events (past week to next two months):
%s`,
		now.Format("Monday 2 January 2006 15:04"), now.Format("2006-01-02T15:04:05Z07:00"),
		now.Location().String(), now.Format("-07:00"), cfg.WeekendText(), weekdayNames[cfg.WeekStart], now.Format("-07:00"),
		strings.Join(names, ", "), voiceLine(cfg), list.String())

	user := text
	if strings.TrimSpace(user) == "" && imageB64 != "" {
		user = "(screenshot attached — extract the events or tasks in it)"
	} else if len(user) > 280 {
		user = "PASTED CONTENT:\n" + user
	}
	content, err := callAIWithImage(ctx, cfg, sys, user, imageB64, "calendar_action", askSchema)
	if err != nil {
		return AskResult{}, err
	}
	var r aiReply
	if err := json.Unmarshal(content, &r); err != nil {
		return AskResult{}, fmt.Errorf("couldn't read the AI reply: %v", err)
	}
	if emptyReply(r) {
		// It said "add" (or "todo") but filled nothing in. Tell it what was missing and ask once more.
		fix := user + "\n\n(Your previous reply had kind \"" + r.Kind + "\" but no items. Put each event in \"events\" with its start date — all-day YYYY-MM-DD if there's no time — or each task in \"todos\".)"
		if again, err2 := callAIWithImage(ctx, cfg, sys, fix, imageB64, "calendar_action", askSchema); err2 == nil {
			var r2 aiReply
			if json.Unmarshal(again, &r2) == nil && !emptyReply(r2) {
				r = r2
			}
		}
		if emptyReply(r) && strings.TrimSpace(cfg.BackupKey) != "" { // still nothing: the backup AI tries
			if out, err2 := callProvider(ctx, strings.TrimSpace(cfg.BackupKey), cfg.BackupModel, sys, user, imageB64, "calendar_action", askSchema); err2 == nil {
				var r3 aiReply
				if json.Unmarshal(out, &r3) == nil && !emptyReply(r3) {
					r = r3
					noteCall(ctx, "The main AI's answer was empty, so the backup AI answered.")
				}
			}
		}
	}
	res := AskResult{Kind: r.Kind, Answer: r.Answer, AllFuture: r.Scope == "future"}
	pick := func(i int) *Event {
		if i >= 0 && i < len(known) {
			e := known[i]
			return &e
		}
		return nil
	}
	switch r.Kind {
	case "add":
		ds, err := aiToDrafts(r.Events, cals)
		if err != nil {
			return res, err
		}
		if len(ds) == 0 && r.Changes.Start != "" {
			// some models put a single new event in "changes" instead of "events"
			c := r.Changes
			if c.Title == "" {
				c.Title = r.Answer
			}
			ds, _ = aiToDrafts([]aiEvent{c}, cals)
		}
		if len(ds) == 0 {
			// "…expires on 26 Nov 2029, remind me 30 days before" — some models file it under todos
			// instead of events. Use what they gave rather than throwing the answer away.
			ds = todosAsDrafts(r.Todos)
		}
		if len(ds) == 0 {
			if td := aiTodos(r.Todos); len(td) > 0 {
				res.Kind, res.Todos = "todo", td
				return res, nil
			}
			return res, fmt.Errorf("it said “add” but listed no event, even when asked again%s", saidText(r.Answer))
		}
		if len(user) <= 280 { // typed, not pasted: "11:30 …" when it's already 14:52 means tomorrow
			for i := range ds {
				forwardIfPast(&ds[i], text, time.Now())
			}
		}
		res.Drafts = ds
	case "answer":
		for _, i := range r.Refs {
			if e := pick(i); e != nil {
				res.Refs = append(res.Refs, *e)
			}
		}
	case "update", "delete":
		t := pick(r.Target)
		if t == nil {
			return AskResult{Kind: "answer", Answer: "I couldn't tell which event you mean — try including its name or day."}, nil
		}
		res.Target = t
		if !t.Recurring {
			res.AllFuture = false
		}
		if r.Kind == "update" && !meantAsChange(*t, text, time.Now()) {
			// "10:00 drive geely" with a past "Test drive Geely car" in the list: that's a new event at
			// 10:00, not a request to move the old one
			if d, err := applyChanges(*t, guardChanges(*t, r.Changes, cals, text), cals); err == nil && !d.Start.IsZero() {
				d.Repeat, d.SetRepeat = Repeat{}, false
				d.Notes = ""
				// a new event goes forward in time: "10:00" when it's already past 10 means tomorrow
				for i := 0; i < 7 && d.Start.Before(time.Now()) && !rePastRef.MatchString(text); i++ {
					d.Start, d.End = d.Start.AddDate(0, 0, 1), d.End.AddDate(0, 0, 1)
				}
				return AskResult{Kind: "add", Drafts: []Draft{d}}, nil
			}
			return AskResult{Kind: "answer", Answer: "Did you want a new event, or to move “" + t.Title + "”? Say “move " + t.Title + " to …” to change the existing one."}, nil
		}
		if r.Kind == "update" {
			d, err := applyChanges(*t, guardChanges(*t, r.Changes, cals, text), cals)
			if err == nil {
				err = shiftAndCheck(&d, *t, text, time.Now())
			}
			if err != nil {
				return res, err
			}
			res.Draft = &d
		}
	case "slots":
		sl := r.Slot
		res.slotReq = &sl
	case "todo":
		res.Todos = aiTodos(r.Todos)
		if len(res.Todos) == 0 {
			// the other way round: kind "todo" but the model filled events
			if ds, err := aiToDrafts(r.Events, cals); err == nil && len(ds) > 0 {
				res.Kind, res.Drafts = "add", ds
				return res, nil
			}
			return res, fmt.Errorf("couldn't find a task in that")
		}
	default:
		return res, fmt.Errorf("the AI gave an unexpected answer — try rephrasing")
	}
	return res, nil
}

func (r aiRepeat) toRepeat() Repeat {
	out := Repeat{Freq: r.Freq, Interval: r.Interval, Weekdays: r.Weekdays, Until: r.Until, Count: r.Count}
	if out.Weekdays == nil {
		out.Weekdays = []int{}
	}
	if out.Freq == "" {
		out.Freq = "none"
	}
	return out
}

// applyChanges merges the AI's partial changes into an existing event.
func applyChanges(t Event, c aiEvent, cals []CalendarInfo) (Draft, error) {
	d := Draft{Title: t.Title, Start: t.Start, End: t.End, AllDay: t.AllDay, Location: t.Location, CalendarID: t.CalendarID}
	if strings.TrimSpace(c.Title) != "" {
		d.Title = strings.TrimSpace(c.Title)
	}
	if c.Location != "" {
		d.Location = c.Location
	}
	if c.Repeat.Freq != "" && c.Repeat.Freq != "keep" {
		d.Repeat, d.SetRepeat = c.Repeat.toRepeat(), true
		d.RepeatText = d.Repeat.Text()
	}
	if c.TimeZone != "" {
		d.TimeZone = c.TimeZone
	}
	if c.Notes != "" {
		d.Notes = c.Notes
	}
	for _, cal := range cals {
		if c.Calendar != "" && strings.EqualFold(cal.Name, c.Calendar) && cal.Writable {
			d.CalendarID = cal.ID
		}
	}
	dur := t.End.Sub(t.Start)
	if c.AllDay && !t.AllDay {
		d.AllDay = true
	}
	if c.Start != "" {
		if d.AllDay {
			s, err := parseDay(c.Start)
			if err != nil {
				return d, fmt.Errorf("bad date %q", c.Start)
			}
			d.Start, d.End = s, s.AddDate(0, 0, 1)
		} else {
			s, err := time.Parse(time.RFC3339, c.Start)
			if err != nil {
				return d, fmt.Errorf("bad time %q", c.Start)
			}
			d.Start = s.Local()
			d.End = d.Start.Add(dur)
		}
	}
	if c.End != "" {
		if d.AllDay {
			if e, err := parseDay(c.End); err == nil && e.After(d.Start) {
				d.End = e
			}
		} else if e, err := time.Parse(time.RFC3339, c.End); err == nil && e.After(d.Start) {
			d.End = e.Local()
		}
	}
	return d, nil
}

// reTrailingMins: a title ending in a usual meeting length ("Meet Miteb to catch up 60").
var reTrailingMins = regexp.MustCompile(`^(.*\S)\s+(15|20|25|30|40|45|50|60|75|90|120|150|180|240)\s*(m|min|mins|minutes)?$`)

// fixTrailingMinutes moves a trailing length out of the title and into the event's end.
func fixTrailingMinutes(d *Draft) {
	m := reTrailingMins.FindStringSubmatch(strings.TrimSpace(d.Title))
	if m == nil {
		return
	}
	d.Title = strings.TrimSpace(m[1])
	if !d.AllDay {
		n, _ := strconv.Atoi(m[2])
		d.End = d.Start.Add(time.Duration(n) * time.Minute)
	}
}

// emptyReply: kind add/todo with nothing usable anywhere in the reply.
func emptyReply(r aiReply) bool {
	if r.Kind != "add" && r.Kind != "todo" {
		return false
	}
	return len(r.Events) == 0 && r.Changes.Start == "" && len(aiTodos(r.Todos)) == 0
}

// saidText quotes the AI's own summary in an error, as a clue.
func saidText(a string) string {
	a = strings.TrimSpace(a)
	if a == "" {
		return ""
	}
	if r := []rune(a); len(r) > 120 {
		a = string(r[:120]) + "…"
	}
	return " — it said: “" + a + "”"
}

func aiTodos(ts []aiTodo) []TodoDraft {
	var out []TodoDraft
	for _, t := range ts {
		if strings.TrimSpace(t.Title) == "" {
			continue
		}
		td := TodoDraft{Title: strings.TrimSpace(t.Title), Notes: t.Notes, HasTime: t.HasTime}
		if t.Due != "" {
			if tt, err := time.Parse(time.RFC3339, t.Due); err == nil {
				l := tt.Local()
				td.Due = &l
			} else if dd, err := parseDay(t.Due); err == nil {
				td.Due, td.HasTime = &dd, false
			}
		}
		out = append(out, td)
	}
	return out
}

// todosAsDrafts turns dated to-dos into events (all-day unless a time was given), for an "add"
// answer whose events landed in the todos list. To-dos without a date are left alone.
func todosAsDrafts(ts []aiTodo) []Draft {
	var out []Draft
	for _, td := range aiTodos(ts) {
		if td.Due == nil {
			continue
		}
		d := Draft{Title: td.Title, Notes: td.Notes}
		if td.HasTime {
			d.Start, d.End = *td.Due, td.Due.Add(time.Hour)
		} else {
			s := time.Date(td.Due.Year(), td.Due.Month(), td.Due.Day(), 0, 0, 0, 0, time.Local)
			d.AllDay, d.Start, d.End = true, s, s.AddDate(0, 0, 1)
		}
		d.ReminderMinutes = reminderBefore(td.Title + " " + td.Notes)
		out = append(out, d)
	}
	return out
}

func aiToDrafts(evs []aiEvent, cals []CalendarInfo) ([]Draft, error) {
	var out []Draft
	for _, e := range evs {
		d := Draft{Title: e.Title, AllDay: e.AllDay, Location: e.Location, Notes: e.Notes, ReminderMinutes: e.ReminderMinutes,
			Repeat: e.Repeat.toRepeat(), TimeZone: e.TimeZone}
		d.RepeatText = d.Repeat.Text()
		for _, c := range cals {
			if e.Calendar != "" && strings.EqualFold(c.Name, e.Calendar) && c.Writable {
				d.CalendarID = c.ID
			}
		}
		if !d.AllDay && len(strings.TrimSpace(e.Start)) == 10 { // "2029-11-26" with no time: an all-day event
			d.AllDay = true
		}
		if d.AllDay {
			s, err := parseDay(e.Start)
			if err != nil {
				return nil, fmt.Errorf("bad date %q", e.Start)
			}
			en, err := parseDay(e.End)
			if err != nil || !en.After(s) {
				en = s.AddDate(0, 0, 1)
			}
			d.Start, d.End = s, en
		} else {
			s, err := time.Parse(time.RFC3339, e.Start)
			if err != nil {
				return nil, fmt.Errorf("bad time %q", e.Start)
			}
			en, err := time.Parse(time.RFC3339, e.End)
			if err != nil || !en.After(s) {
				en = s.Add(time.Hour)
			}
			d.Start, d.End = s.Local(), en.Local()
		}
		fixTrailingMinutes(&d)
		out = append(out, d)
	}
	return out, nil
}

// voiceLine sets the tone of answers (Settings → AI personality).
func voiceLine(cfg *Config) string {
	name := strings.TrimSpace(cfg.Name)
	who := ""
	if name != "" {
		who = " The user's name is " + name + "."
	}
	switch cfg.Voice {
	case "formal":
		return "Tone for answers: concise, polite and professional, no emoji." + who
	case "fun":
		return "Tone for answers: playful and witty, a light joke or emoji is welcome, but always accurate and short." + who
	default:
		return "Tone for answers: warm and friendly, plain words, at most one emoji." + who
	}
}

var errNoKey = fmt.Errorf("add your OpenRouter key in Settings to use AI")

// callAI sends one structured-output chat request to OpenRouter (sk-or-… keys) or OpenAI.
func callAI(ctx context.Context, cfg *Config, sys, user, schemaName string, schema map[string]any) ([]byte, error) {
	return callAIWithImage(ctx, cfg, sys, user, "", schemaName, schema)
}

// callAIWithImage is callAI with an optional base64 JPEG (screenshots/photos; needs a vision model).
func callAIWithImage(ctx context.Context, cfg *Config, sys, user, imageB64, schemaName string, schema map[string]any) ([]byte, error) {
	if !hasAI(cfg) {
		return nil, errNoKey
	}
	// one provider, with one more try on a dropped connection or a busy server
	try := func(key, model string) ([]byte, error) {
		out, err := callProvider(ctx, key, model, sys, user, imageB64, schemaName, schema)
		if err != nil && retryable(err) && ctx.Err() == nil {
			select {
			case <-time.After(1500 * time.Millisecond):
				out, err = callProvider(ctx, key, model, sys, user, imageB64, schemaName, schema)
			case <-ctx.Done():
			}
		}
		return out, err
	}
	mainKey, backupKey := strings.TrimSpace(cfg.OpenAIKey), strings.TrimSpace(cfg.BackupKey)
	var mainErr error
	if mainKey != "" {
		out, err := try(mainKey, cfg.OpenAIModel)
		if err == nil {
			recordAI(nil, cfg.OpenAIModel)
			return out, nil
		}
		mainErr = err
	}
	if backupKey == "" {
		recordAI(mainErr, cfg.OpenAIModel)
		return nil, mainErr
	}
	// the main AI failed (or there is none): the backup tries
	out, err := try(backupKey, cfg.BackupModel)
	if err == nil {
		if mainErr != nil {
			why, _ := explainAI(mainErr, cfg.OpenAIModel)
			noteCall(ctx, "The main AI didn't work — "+why+" — so the backup AI answered.")
			recordAI(mainErr, cfg.OpenAIModel) // still worth seeing in Settings
		}
		return out, nil
	}
	if mainErr == nil {
		recordAI(err, cfg.BackupModel)
		return nil, err
	}
	both := &bothFailed{Main: mainErr, Backup: err, MainModel: cfg.OpenAIModel, BackupModel: cfg.BackupModel}
	recordAI(both, cfg.OpenAIModel)
	return nil, both
}

// bothFailed: the main and the backup AI both failed.
type bothFailed struct {
	Main, Backup           error
	MainModel, BackupModel string
}

func (b *bothFailed) Error() string {
	return "main AI: " + b.Main.Error() + "; backup AI: " + b.Backup.Error()
}

// callInfo collects notes about how a request was answered (e.g. "the backup AI answered").
type callInfo struct{ notes []string }
type callInfoKey struct{}

func withCallInfo(ctx context.Context) (context.Context, *callInfo) {
	ci := &callInfo{}
	return context.WithValue(ctx, callInfoKey{}, ci), ci
}

func noteCall(ctx context.Context, note string) {
	if ci, ok := ctx.Value(callInfoKey{}).(*callInfo); ok {
		ci.notes = append(ci.notes, note)
	}
}

// retryable: network trouble or a "try again" status (429, 5xx) — not a bad key or a bad request.
func retryable(err error) bool {
	var ae *aiError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.Network || ae.Timeout || ae.Status == 429 || ae.Status >= 500
}

// hasAI: a main or backup OpenRouter/OpenAI key is set.
func hasAI(cfg *Config) bool {
	return strings.TrimSpace(cfg.OpenAIKey) != "" || strings.TrimSpace(cfg.BackupKey) != ""
}

func callRemote(ctx context.Context, cfg *Config, sys, user, imageB64, schemaName string, schema map[string]any) ([]byte, error) {
	return callProvider(ctx, cfg.OpenAIKey, cfg.OpenAIModel, sys, user, imageB64, schemaName, schema)
}

// effectiveModel: which service a key belongs to and the exact model name that will be sent —
// used for requests and shown in Settings, so the two can never disagree.
// sk-or-… is OpenRouter (bare names get "openai/"); any other sk-… is OpenAI, which only has its
// own models, so an OpenRouter-style name like google/gemini-2.5-flash becomes gpt-4o-mini.
func effectiveModel(key, model string) (provider, sent string) {
	model = strings.TrimSpace(model)
	if model == "" {
		model = "gpt-4o-mini"
	}
	if strings.HasPrefix(strings.TrimSpace(key), "sk-or-") {
		if !strings.Contains(model, "/") {
			model = "openai/" + model
		}
		return "OpenRouter", model
	}
	if strings.Contains(model, "/") {
		if strings.HasPrefix(model, "openai/") {
			return "OpenAI", strings.TrimPrefix(model, "openai/")
		}
		return "OpenAI", "gpt-4o-mini"
	}
	return "OpenAI", model
}

// fitModel corrects a saved model name to one the key's service actually has (what Settings shows).
func fitModel(key, model string) string {
	if strings.TrimSpace(key) == "" {
		return model
	}
	p, sent := effectiveModel(key, model)
	if p == "OpenAI" {
		return sent
	}
	return strings.TrimSpace(model)
}

// callProvider sends one structured request with the given key (sk-or-… OpenRouter, sk-… OpenAI) and model.
// testAIBase points callProvider at a local test server (tests only).
var testAIBase string

func callProvider(ctx context.Context, key, model, sys, user, imageB64, schemaName string, schema map[string]any) ([]byte, error) {
	key = strings.TrimSpace(key)
	provider, model := effectiveModel(key, model)
	base := "https://api.openai.com/v1"
	if provider == "OpenRouter" {
		base = "https://openrouter.ai/api/v1"
	}
	if testAIBase != "" {
		base = testAIBase
	}
	body := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{"role": "system", "content": sys},
			{"role": "user", "content": userContent(user, imageB64)},
		},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": schemaName, "strict": true, "schema": schema},
		},
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/chat/completions", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Title", "Smart Cal")
	req.Header.Set("HTTP-Referer", "https://go.sala.company")
	resp, err := (&http.Client{Timeout: 70 * time.Second}).Do(req)
	if err != nil {
		var ne interface{ Timeout() bool }
		timeout := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
		return nil, &aiError{Provider: provider, Model: model, Network: !timeout, Timeout: timeout, Msg: err.Error()}
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		var e struct {
			Error struct {
				Message  string `json:"message"`
				Metadata struct {
					Raw string `json:"raw"`
				} `json:"metadata"`
			} `json:"error"`
		}
		_ = json.Unmarshal(rb, &e)
		msg := e.Error.Message
		if e.Error.Metadata.Raw != "" && !strings.Contains(msg, e.Error.Metadata.Raw) {
			msg += " — " + truncate(e.Error.Metadata.Raw, 200) // OpenRouter passes the model provider's own words here
		}
		if msg == "" {
			msg = truncate(strings.TrimSpace(string(rb)), 300)
		}
		return nil, &aiError{Provider: provider, Model: model, Status: resp.StatusCode, Msg: msg}
	}
	var cr struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rb, &cr); err != nil || len(cr.Choices) == 0 {
		return nil, &aiError{Provider: provider, Model: model, Msg: "an answer Smart Cal couldn't read: " + truncate(strings.TrimSpace(string(rb)), 200)}
	}
	if r := cr.Choices[0].Message.Refusal; r != "" {
		return nil, &aiError{Provider: provider, Model: model, Msg: "the model declined: " + r}
	}
	c := strings.TrimSpace(cr.Choices[0].Message.Content)
	c = strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(c, "```json"), "```"), "```")
	return []byte(c), nil
}

func userContent(text, imageB64 string) any {
	if imageB64 == "" {
		return text
	}
	return []map[string]any{
		{"type": "text", "text": text},
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64," + imageB64}},
	}
}

func parseDay(s string) (time.Time, error) {
	if len(s) >= 10 {
		s = s[:10]
	}
	return time.ParseInLocation("2006-01-02", s, time.Local)
}

// reEditIntent: words that ask to change or remove an existing event (English and Arabic).
var reEditIntent = regexp.MustCompile(`(?i)\b(move|moved|reschedul\w*|change|chang\w+|push|postpone|delay|shift|bring|cancel|delete|remove|rename|retitle|extend|shorten|update|make (it|this|that|the)|instead|earlier|later)\b|انقل|نقل|أجل|اجل|أخر|اخر|غير|غيّر|عدل|عدّل|الغ|ألغ|احذف|امسح|بدل|بدّل`)

// reDayWords: the user named a day ("today", "Sunday", "6 Dec", "next week", Arabic day words) —
// then a time that has passed stays where they put it.
var reDayWords = regexp.MustCompile(`(?i)\b(today|tonight|this (?:morning|afternoon|evening)|tomorrow|tmrw|tmr|yesterday|now|` +
	`sunday|monday|tuesday|wednesday|thursday|friday|saturday|sun|mon|tue|tues|wed|thu|thur|thurs|fri|sat|` +
	`january|february|march|april|june|july|august|september|october|november|december|jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec|` +
	`\d{1,2}(?:st|nd|rd|th)|\d{1,2}[/.]\d{1,2}|\d{4}-\d{1,2}-\d{1,2}|next|week|month|weekend|in \d+ (?:days?|weeks?|hours?|minutes?|mins?))\b|` +
	`اليوم|الليلة|الليله|بكرة|بكره|باكر|غدا|غداً|أمس|امس|السبت|الأحد|الاحد|الاثنين|الإثنين|الثلاثاء|الأربعاء|الاربعاء|الخميس|الجمعة|الجمعه`)

// forwardIfPast: a new timed event the AI put earlier today (or in the past) when the user gave only
// a time — "11:30 get small cup for Diana" at 14:52 — goes to the next time that time comes round.
func forwardIfPast(d *Draft, text string, now time.Time) {
	if d.AllDay || !d.Start.Before(now) || reDayWords.MatchString(text) || rePastRef.MatchString(text) {
		return
	}
	for i := 0; i < 7 && d.Start.Before(now); i++ {
		d.Start, d.End = d.Start.AddDate(0, 0, 1), d.End.AddDate(0, 0, 1)
	}
}

// rePastRef: the user is pointing at something that already happened.
var rePastRef = regexp.MustCompile(`(?i)\b(yesterday|last|earlier today|this morning|ago|previous|missed)\b|أمس|امس|الماضي|البارحة`)

// meantAsChange: should an AI "update" really change this existing event? Only when the words ask
// for a change, and — for an event that has already ended — only when they point back at it.
func meantAsChange(t Event, text string, now time.Time) bool {
	if !reEditIntent.MatchString(text) {
		return false
	}
	if t.End.Before(now) && !rePastRef.MatchString(text) {
		return false
	}
	return true
}

// ---- keeping AI edits honest ----
// Models (especially the small on-device one) tend to fill every field of an edit. Only keep the
// parts the user actually talked about, and do relative date maths ourselves.

var (
	reRename    = regexp.MustCompile(`(?i)\b(rename|call it|retitle|title|name it|change the name)\b|اسم|سمّ|سمي|عنوان`)
	reRepeatW   = regexp.MustCompile(`(?i)\b(every|daily|weekly|monthly|yearly|annually|repeat\w*|recurr\w*|each)\b|كل |يومي|أسبوعي|اسبوعي|شهري|سنوي|كرر|كرّر|تكرار|متكرر`)
	reAllDayW   = regexp.MustCompile(`(?i)\b(all[- ]day|whole day|full day)\b|طول اليوم|اليوم كامل|يوم كامل|كل اليوم`)
	reDurW      = regexp.MustCompile(`(?i)\b(for \d|for an? (hour|half)|until|till|longer|shorter|extend|end(s|ing)? at|finish\w*|\d+\s*(h|hr|hrs|hours?|m|min|mins|minutes?) long|\d{1,2}(:\d\d)?\s*(am|pm)?\s*[-–]\s*\d)|لمدة|حتى|أطول|اطول|أقصر|اقصر|ينتهي|تنتهي|مدّد|مدد`)
	reNotesW    = regexp.MustCompile(`(?i)\bnotes?\b|ملاحظ`)
	reTZW       = regexp.MustCompile(`(?i)\b(time ?zone|tz)\b|توقيت|المنطقة الزمنية`)
	reShift     = regexp.MustCompile(`(?i)\b(?:in |by |to |for )?(a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|\d+)\s+(day|week|month|year)s?\s+(from now|from today|later|ahead|forward|earlier|before|back|sooner)\b`)
	reShiftBy   = regexp.MustCompile(`(?i)\b(postpone|push|delay|move|shift|bring)\b(.*?)\bby\s+(a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|\d+)\s+(day|week|month|year)s?\b`)
	reBackward  = regexp.MustCompile(`(?i)\b(earlier|before|back|sooner)\b`) // after the amount: "2 days earlier", "a week back"
	reEarlierW  = regexp.MustCompile(`(?i)\b(earlier|sooner)\b|\bup\s*$`)    // around "move … by N": "move it up by", "by 2 days earlier"
	reLaterVerb = regexp.MustCompile(`(?i)\b(push|postpone|delay)\b`)
	rePastOK    = regexp.MustCompile(`(?i)\b(yesterday|last|ago|earlier|sooner|before)\b`)
)

var numWords = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12}

func guardChanges(t Event, c aiEvent, cals []CalendarInfo, text string) aiEvent {
	low := strings.ToLower(text)
	if !reRename.MatchString(text) {
		c.Title = ""
	}
	if c.Location != "" && !strings.Contains(low, strings.ToLower(strings.TrimSpace(c.Location))) {
		c.Location = "" // a place the user never said (often a calendar name) — keep the old one
	}
	if c.Calendar != "" && !strings.Contains(low, strings.ToLower(c.Calendar)) {
		c.Calendar = ""
	}
	if !reRepeatW.MatchString(text) {
		c.Repeat = aiRepeat{Freq: "keep"}
	}
	if !reAllDayW.MatchString(text) {
		c.AllDay = t.AllDay
	}
	if !reDurW.MatchString(text) {
		c.End = "" // keep the length
	}
	if !reNotesW.MatchString(text) {
		c.Notes = ""
	}
	if !reTZW.MatchString(text) {
		c.TimeZone = ""
	}
	return c
}

// shiftAndCheck applies "1 month from now", "2 weeks later", "push it by 3 days" exactly, and refuses
// edits that would silently land in the past.
func shiftAndCheck(d *Draft, t Event, text string, now time.Time) error {
	dur := t.End.Sub(t.Start)
	n, unit, base := 0, "", t.Start
	if m := reShift.FindStringSubmatch(text); m != nil {
		n, unit = parseCount(m[1]), strings.ToLower(m[2])
		dir := strings.ToLower(m[3])
		if strings.HasPrefix(dir, "from") {
			// "1 month from now": that date, at the event's usual time
			base = time.Date(now.Year(), now.Month(), now.Day(), t.Start.Hour(), t.Start.Minute(), 0, 0, t.Start.Location())
		}
		// "2 days earlier", "a week back" = earlier — except "push/postpone/delay it a week back", which is later
		if reBackward.MatchString(dir) && !(dir == "back" && reLaterVerb.MatchString(text)) {
			n = -n
		}
	} else if loc := reShiftBy.FindStringSubmatchIndex(text); loc != nil {
		m := reShiftBy.FindStringSubmatch(text)
		n, unit = parseCount(m[3]), strings.ToLower(m[4])
		// "push back / postpone / delay / move by" = later. Earlier only when it says so:
		// "bring it forward by", "move it up by", "move it by 2 days earlier". The words of the
		// title ("back massage") never count.
		after := strings.Fields(text[loc[1]:])
		if len(after) > 2 {
			after = after[:2]
		}
		earlier := reEarlierW.MatchString(strings.TrimSpace(m[2])) || reEarlierW.MatchString(strings.Join(after, " "))
		if strings.EqualFold(m[1], "bring") && !strings.Contains(strings.ToLower(m[2]), "later") {
			earlier = true
		}
		if earlier {
			n = -n
		}
	}
	if unit != "" && n != 0 {
		var s time.Time
		switch unit {
		case "day":
			s = base.AddDate(0, 0, n)
		case "week":
			s = base.AddDate(0, 0, 7*n)
		case "month":
			s = base.AddDate(0, n, 0)
		case "year":
			s = base.AddDate(n, 0, 0)
		}
		d.Start, d.End, d.AllDay = s, s.Add(dur), t.AllDay
		if t.AllDay {
			days := int((dur + 12*time.Hour) / (24 * time.Hour))
			if days < 1 {
				days = 1
			}
			d.End = s.AddDate(0, 0, days)
		}
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if d.Start.Before(today) && !t.Start.Before(today) && !rePastOK.MatchString(text) {
		return fmt.Errorf("that would move “%s” into the past (%s) — try saying the date, e.g. “move it to 9 December”",
			t.Title, d.Start.Format("Mon 2 Jan 2006"))
	}
	return nil
}

func parseCount(s string) int {
	s = strings.ToLower(s)
	if n, ok := numWords[s]; ok {
		return n
	}
	n, _ := strconv.Atoi(s)
	return n
}
