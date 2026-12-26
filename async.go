package main

import (
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// remoteStore는 UI 스레드에서만 바꾼다. Cmd에는 요청 값과 백엔드만 넘긴다.
type remoteStore struct {
	generation                  int
	calendarsRequested, ready   bool
	requested                   map[string]bool
	loaded                      map[string]time.Time
	failures                    map[string]string
	search, searching, searched int
	writes                      []change
	quitting                    bool
}

func (r *remoteStore) refresh() {
	r.generation++
	r.calendarsRequested = false
	r.requested = map[string]bool{}
	r.failures = map[string]string{}
	r.searching = 0
	if r.loaded == nil {
		r.loaded = map[string]time.Time{}
	}
}

type calendarsLoaded struct {
	generation int
	cals       []calendar
}
type eventsLoaded struct {
	generation, search int
	month              string
	events             []event
	err                error
}
type writeDone struct {
	id  string
	err error
}

func (m model) loadRemote() tea.Cmd {
	s := m.db
	r := s.remote
	if r == nil || r.quitting {
		return nil
	}
	b, gen := s.b, r.generation
	var cmds []tea.Cmd
	if !r.calendarsRequested {
		r.calendarsRequested = true
		cmds = append(cmds, func() tea.Msg { return calendarsLoaded{gen, b.calendars()} })
	}
	if !r.ready || len(r.writes) > 0 {
		return tea.Batch(cmds...)
	}
	if slices.Contains(m.stack, mSearch) && r.search != r.searched && r.search != r.searching {
		n, today := r.search, m.today
		r.searching = n
		cmds = append(cmds, func() tea.Msg {
			evs, err := b.events(today.AddDate(0, 0, -searchSpan), today.AddDate(0, 0, searchSpan+1))
			return eventsLoaded{generation: gen, search: n, events: evs, err: err}
		})
	}
	// 빠르게 달을 넘겨도 지난 화면의 조회가 무한히 쌓이지 않게 한다.
	active := 0
	for _, busy := range r.requested {
		if busy {
			active++
		}
	}
	request := func(t time.Time, prefetch bool) {
		key := t.Format("2006-01")
		if _, ok := r.requested[key]; ok || active >= 3 {
			return
		}
		if at := r.loaded[key]; !at.IsZero() && (prefetch || time.Since(at) < refreshGap) {
			return
		}
		active++
		r.requested[key] = true
		from := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.Local)
		cmds = append(cmds, func() tea.Msg {
			evs, err := b.events(from, from.AddDate(0, 1, 0))
			return eventsLoaded{generation: gen, month: key, events: evs, err: err}
		})
	}
	request(m.cursor, false)
	switch m.view {
	case vWeek:
		first := m.cursor.AddDate(0, 0, -((int(m.cursor.Weekday()) - int(weekStart) + 7) % 7))
		request(first, false)
		request(first.AddDate(0, 0, 6), false)
	case vAgenda:
		for d := m.cursor.AddDate(0, 0, 1-m.cursor.Day()).AddDate(0, 1, 0); d.Before(m.cursor.AddDate(0, 0, 120)); d = d.AddDate(0, 1, 0) {
			request(d, false)
		}
	default:
		if !r.loaded[m.cursor.Format("2006-01")].IsZero() {
			request(addMonths(m.cursor, -1), true)
			request(addMonths(m.cursor, 1), true)
		}
	}
	return tea.Batch(cmds...)
}

func (m model) receiveRemote(msg tea.Msg) (tea.Model, tea.Cmd) {
	s := m.db
	r := s.remote
	switch x := msg.(type) {
	case calendarsLoaded:
		if x.generation != r.generation {
			return m, nil
		}
		if x.cals == nil {
			r.failures[""] = L("캘린더를 불러오지 못했습니다", "Could not load calendars")
			return m, nil
		}
		if !r.ready {
			s.cfg.reload()
			s.cfg.writeConfig(x.cals)
		}
		s.cals = x.cals
		r.ready = true

		if m.top() == mForm && m.form.calID == "" {
			m.form.cals = s.writableCals()
			m.form.calID = s.defaultCal().id
			m.form.err = ""
		}
	case eventsLoaded:
		if x.generation != r.generation {
			return m, nil
		}
		if x.search != 0 {
			if x.search == r.search && slices.Contains(m.stack, mSearch) {
				r.searched = x.search
				m.setSearch(x.events, x.err)
				m.searchSel = min(m.searchSel, max(0, len(m.searchHits())-1))
			}
			return m, nil
		}
		r.requested[x.month] = false
		if x.err != nil {
			r.failures[x.month] = x.err.Error()
			if _, ok := s.months[x.month]; ok {
				return m, nil
			}
		} else {
			r.loaded[x.month] = time.Now()
		}
		s.months[x.month] = x.events
		if x.month == m.cursor.Format("2006-01") {
			m.daySel = min(m.daySel, len(s.on(m.cursor)))
			if m.top() == mDetail && !m.detail.writable && m.detail.id != "" {
				for _, e := range s.on(m.cursor) {
					if e.id == m.detail.id && e.calID == m.detail.calID && e.start.Equal(m.detail.start) {
						m.detail = e
						break
					}
				}
			}
		}
	case writeDone:
		return m.finishWrite(x)
	}
	return m, nil
}

func (m model) status() string {
	r := m.db.remote
	if r == nil {
		return ""
	}
	if len(r.writes) > 0 {
		return L("동기화 중… ", "Syncing… ")
	}
	key := m.cursor.Format("2006-01")
	if e := r.failures[""]; e != "" {
		return e + " "
	}
	if e := r.failures[key]; e != "" {
		return e + " "
	}
	if !r.ready || r.requested[key] && r.loaded[key].IsZero() {
		return L("불러오는 중… ", "Loading… ")
	}
	return ""
}

type change struct {
	e, original event
	sp          span
	remove      bool
	source      modalKind
	cursor      time.Time
	input       int
}

func (c change) replaces(e event) bool {
	return c.e.id != "" && e.id == c.e.id && e.calID == c.original.calID &&
		(e.occ.Equal(c.e.occ) || c.sp == spanFuture && !e.occ.Before(c.e.occ))
}

func (c change) apply(evs []event, include bool) []event {
	out := make([]event, 0, len(evs)+1)
	for _, e := range evs {
		if !c.replaces(e) {
			out = append(out, e)
		}
	}
	if include && !c.remove {
		out = append(out, c.e)
	}
	return out
}

func (r *remoteStore) preview(evs []event, d time.Time) []event {
	for _, c := range r.writes {
		evs = c.apply(evs, c.e.on(d))
	}
	return evs
}

func (c change) run(b backend) tea.Cmd {
	return func() tea.Msg {
		if c.remove {
			return writeDone{err: b.remove(c.e, c.sp)}
		}
		id, err := b.save(c.e, c.sp)
		return writeDone{id, err}
	}
}

func (m model) submit(c change) (tea.Model, tea.Cmd) {
	r := m.db.remote
	c.source, c.cursor, c.input = m.top(), m.cursor, m.input
	c.original = m.detail
	c.e.writable = false // 서버가 회차 ID를 돌려줄 때까지 재편집 방지
	m.db.err = ""
	if c.remove {
		m = m.pop().pop()
	} else {
		m = m.pop()
		if !c.e.on(m.cursor) {
			m = m.move(dateOf(c.e.start))
		}
		if m.top() == mDetail && c.e.id != "" {
			m.detail = c.e
		}
	}
	r.writes = append(r.writes, c)
	day := m.db.on(m.cursor)
	m.daySel = min(m.daySel, len(day))
	if !c.remove {
		if i := slices.Index(day, c.e); i >= 0 {
			m.daySel = i + 1
		}
	}
	if len(r.writes) == 1 {
		return m, c.run(m.db.b)
	}
	return m, nil
}

func (m model) finishWrite(x writeDone) (tea.Model, tea.Cmd) {
	s := m.db
	r := s.remote
	c := r.writes[0]
	r.writes = r.writes[1:]
	// 쓰기 전에 시작한 조회가 나중에 도착해도 변경 내용을 덮지 않는다.
	r.refresh()
	clear(r.loaded)
	if x.err != nil {
		s.err = x.err.Error()
		m.reload = false
		if m.top() == mDetail && m.detail == c.e {
			m.detail = c.original
		}
		// 사용자가 다른 화면으로 이동하지 않았으면 실패한 입력을 다시 보여 준다.
		if !c.remove && m.input == c.input && !r.quitting {
			m = m.move(c.cursor).push(c.source)
			switch c.source {
			case mForm:
				m.form.err = s.err
			case mQuick:
				m.gotoErr = s.err
				m.quickIn.Focus()
			case mMove:
				m.gotoErr = s.err
				m.moveIn.Focus()
			}
		}
		r.quitting = false
	} else {
		if !c.remove {
			s.cfg.LastCalendar = c.e.calID
			s.cfg.save()
		}
		// 서버 재조회가 끝날 때까지 성공한 변경을 캐시에 유지한다.
		saved := c.e
		saved.id = x.id
		for key, evs := range s.months {
			include := key >= saved.start.Format("2006-01") && key <= saved.lastDay().Format("2006-01")
			patched := c.apply(evs, false)
			if include && !c.remove {
				patched = append(patched, saved)
			}
			s.months[key] = patched
		}
		if !c.remove {
			key := saved.start.Format("2006-01")
			if _, ok := s.months[key]; !ok {
				s.months[key] = []event{saved}
			}
			if m.top() == mDetail && m.detail == c.e {
				m.detail = saved
			}
		}
	}
	if slices.Contains(m.stack, mSearch) {
		r.search++
		m.searchAll = nil
	}
	if len(r.writes) > 0 {
		return m, r.writes[0].run(s.b)
	}
	if r.quitting {
		return m, tea.Quit
	}
	return m, nil
}

func (m model) quit() (tea.Model, tea.Cmd) {
	if r := m.db.remote; r != nil && len(r.writes) > 0 {
		r.quitting = true
		return m, nil
	}
	return m, tea.Quit
}
