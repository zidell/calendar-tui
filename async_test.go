package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestRemoteNavigation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "calendarList") {
			fmt.Fprint(w, `{"items":[{"id":"c","accessRole":"owner","summary":"test"}]}`)
			return
		}
		close(started)
		<-release
		fmt.Fprint(w, `{"items":[]}`)
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	m := newModel(&googleBackend{hc: srv.Client(), api: srv.URL}, &settings{readOnly: true})
	calendars := m.loadRemote()
	if calendars == nil || len(m.db.cals) > 0 {
		t.Fatal("blocking startup")
	}
	next, month := m.Update(calendars())
	m = next.(model)
	result := make(chan tea.Msg, 1)
	go func() { result <- month() }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no request")
	}
	before := m.cursor
	now := time.Now()
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(model)
	update := time.Since(now)
	now = time.Now()
	frame := m.View()
	t.Logf("pending API: Update %v, View %v, %d bytes", update, time.Since(now), len(frame))
	if !m.cursor.Equal(addMonths(before, 1)) || !strings.Contains(frame, monthTitle(m.cursor)) {
		t.Fatal("month not visible")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m = next.(model)
	if m.top() != mSearch || m.db.remote.searching == 0 {
		t.Fatal("search did not open")
	}
	m.searchIn.SetValue("회의")
	gen := m.db.remote.generation
	next, _ = m.Update(eventsLoaded{generation: gen, search: m.db.remote.search, events: []event{{title: "회의", calID: "c", start: before, end: before}}})
	m = next.(model)
	if len(m.searchHits()) != 1 {
		t.Fatal("query lost")
	}
	close(release)
	next, _ = m.Update(<-result)
	if !next.(model).cursor.Equal(addMonths(before, 1)) {
		t.Fatal("late response moved cursor")
	}
}

func readyRemote() model {
	m := newModel(&googleBackend{}, &settings{readOnly: true})
	m.db.cals = []calendar{{id: "c", writable: true}}
	m.db.remote.ready = true
	m.db.remote.calendarsRequested = true
	return m
}

func TestRemoteWrite(t *testing.T) {
	m := readyRemote()
	gen := m.db.remote.generation
	d := m.today.AddDate(0, 0, 1)
	e := event{title: "meeting", calID: "c", start: d, end: d.Add(time.Hour)}
	next, cmd := m.push(mQuick).commit(e, spanThis)
	m = next.(model)
	if cmd == nil || m.top() != mNone || !m.cursor.Equal(d) || len(m.db.on(d)) != 1 {
		t.Fatal("save preview")
	}
	m = m.move(d.AddDate(0, 0, 2))
	next, _ = m.Update(writeDone{id: "new"})
	m = next.(model)
	next, _ = m.Update(eventsLoaded{generation: gen, month: d.Format("2006-01")})
	m = next.(model)
	if !m.cursor.Equal(d.AddDate(0, 0, 2)) || len(m.db.on(d)) != 1 || m.db.on(d)[0].id != "new" {
		t.Fatal("stale read or cursor jump")
	}
	m.detail = m.db.on(d)[0]
	m.detail.writable = true
	next, cmd = m.move(d).push(mDetail).push(mConfirm).updateConfirm(enterKey)
	m = next.(model)
	if cmd == nil || m.top() != mNone || len(m.db.on(d)) != 0 {
		t.Fatal("delete preview")
	}
	next, _ = m.Update(writeDone{err: errors.New("offline")})
	m = next.(model)
	if len(m.db.on(d)) != 1 || m.db.err != "offline" {
		t.Fatal("delete rollback")
	}
}

func TestRemoteQueueAndQuit(t *testing.T) {
	m := readyRemote()
	for i := range 2 {
		next, cmd := m.push(mQuick).commit(event{start: m.today, end: m.today, calID: "c"}, spanThis)
		m = next.(model)
		if (cmd != nil) != (i == 0) {
			t.Fatal("writes not serialized")
		}
	}
	if _, cmd := m.quit(); cmd != nil {
		t.Fatal("quit dropped writes")
	}
	next, cmd := m.Update(writeDone{id: "1"})
	if cmd == nil {
		t.Fatal("second write missing")
	}
	_, cmd = next.(model).Update(writeDone{id: "2"})
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("quit not resumed")
	}
}

func TestRemoteFailedSave(t *testing.T) {
	for _, navigate := range []bool{false, true} {
		m := readyRemote()
		next, _ := m.openQuick()
		m = next.(model)
		m.quickIn.SetValue("meeting")
		next, _ = m.Update(enterKey)
		m = next.(model)
		if navigate {
			next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
			m = next.(model)
		}
		cursor := m.cursor
		next, _ = m.Update(writeDone{err: errors.New("offline")})
		m = next.(model)
		if len(m.db.on(m.today)) != 0 || m.db.err == "" {
			t.Fatal("save rollback")
		}
		if navigate {
			if m.top() != mNone || !m.cursor.Equal(cursor) {
				t.Fatal("late failure changed the new screen")
			}
		} else if m.top() != mQuick || m.quickIn.Value() != "meeting" {
			t.Fatal("lost draft")
		}
	}
}
