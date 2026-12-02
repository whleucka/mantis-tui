package tui

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/whleucka/mantis-tui/internal/mantis"
)

// newIssuesMsg reports issues that appeared in a host's list.
type newIssuesMsg struct {
	host   string
	issues []mantis.Issue
}

// detectNew returns the issues in all that the list has not shown before.
// The first complete load (and the first after a filter change) only
// records what is there. Issues the user reported are never new.
func (l *listModel) detectNew(all []mantis.Issue) []mantis.Issue {
	first := !l.baselined
	l.baselined = true
	var news []mantis.Issue
	for _, is := range all {
		if l.known[is.ID] {
			continue
		}
		l.known[is.ID] = true
		if !first && (l.meID == 0 || is.Reporter.ID != l.meID) {
			news = append(news, is)
		}
	}
	return news
}

// announce reports new issues found by a completed load.
func (l *listModel) announce(all []mantis.Issue) tea.Cmd {
	news := l.detectNew(all)
	if len(news) == 0 {
		return nil
	}
	msg := newIssuesMsg{host: l.host(), issues: news}
	return func() tea.Msg { return msg }
}

func (m *Model) onNewIssues(msg newIssuesMsg) tea.Cmd {
	var parts []string
	ids := make([]int, len(msg.issues))
	for i, is := range msg.issues {
		ids[i] = is.ID
		if i == 3 {
			parts = append(parts, fmt.Sprintf("and %d more", len(msg.issues)-3))
		} else if i < 3 {
			parts = append(parts, clean(fmt.Sprintf("#%d %s", is.ID, is.Summary)))
		}
	}
	where := ""
	if !m.isCurrent(msg.host) {
		where = " on " + msg.host
	}
	m.status.info(fmt.Sprintf("%d new%s: %s", len(msg.issues), where, strings.Join(parts, ", ")))
	title := fmt.Sprintf("mantis-tui: %d new on %s", len(msg.issues), msg.host)
	return m.notify(alert{host: msg.host, ids: ids}, title, parts)
}

// alert is what clicking a notification opens: the issue when there is
// one, else the host's list with the first of them selected.
type alert struct {
	host string
	ids  []int
}

// keepAlerts is how many sent notifications stay clickable.
const keepAlerts = 50

// notify sends a desktop notification through the terminal when they're
// on, with one line of body per issue. In kitty a click opens what a is
// about; other terminals get a plain OSC 9 with no click.
func (m *Model) notify(a alert, title string, lines []string) tea.Cmd {
	if !m.opts.Notify {
		return nil
	}
	if !m.opts.Kitty {
		return tea.Raw(osc9(title + ": " + strings.Join(lines, " · ")))
	}
	m.alertSeq++
	id := fmt.Sprintf("mantis-tui-%d", m.alertSeq)
	m.alerts[id] = a
	delete(m.alerts, fmt.Sprintf("mantis-tui-%d", m.alertSeq-keepAlerts))
	return tea.Raw(osc99(id, title, strings.Join(lines, "\n")))
}

// osc9 is the desktop-notification escape sequence most modern terminals
// understand; others ignore it. Issue summaries are untrusted, so it keeps
// control characters out of the terminal.
func osc9(text string) string { return "\x1b]9;" + clean(text) + "\x07" }

// osc99 is kitty's desktop notification: a title and a body, both base64
// so no text reaches the terminal as-is. Activating it focuses the window
// and reports back with id (see clickedAlert).
func osc99(id, title, body string) string {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return "\x1b]99;i=" + id + ":d=0:e=1:a=focus,report:f=" + enc("mantis-tui") + ";" + enc(clean(title)) + "\x1b\\" +
		"\x1b]99;i=" + id + ":e=1:p=body;" + enc(body) + "\x1b\\"
}

// clickedAlert reads the id from kitty's report that a notification was
// activated: OSC 99 ; i=<id> ; ST. Other OSC 99 replies have a p= key.
func clickedAlert(seq string) (string, bool) {
	s, ok := strings.CutPrefix(seq, "\x1b]99;")
	if !ok {
		return "", false
	}
	meta, _, _ := strings.Cut(s, ";")
	id := ""
	for _, kv := range strings.Split(meta, ":") {
		if strings.HasPrefix(kv, "p=") {
			return "", false
		}
		if v, ok := strings.CutPrefix(kv, "i="); ok {
			id = v
		}
	}
	return id, id != ""
}

// onAlertClicked opens what a clicked notification was about, unless the
// user is in the middle of something.
func (m *Model) onAlertClicked(id string) tea.Cmd {
	a, ok := m.alerts[id]
	if !ok || len(a.ids) == 0 {
		return nil
	}
	if m.cur == nil || m.busy() || m.cur.screen == screenCreate {
		m.status.info(fmt.Sprintf("finish here first, then go to #%d on %s", a.ids[0], a.host))
		return nil
	}
	var cmds []tea.Cmd
	if !m.isCurrent(a.host) {
		cmds = append(cmds, m.selectHost(a.host))
		if !m.isCurrent(a.host) {
			return tea.Batch(cmds...) // the host is gone from the config
		}
	}
	hv := m.cur
	if len(a.ids) > 1 {
		hv.screen, hv.issue = screenList, nil
		hv.list.cursorTo(m, a.ids[0])
		return tea.Batch(cmds...)
	}
	var trail []int // back returns to the issue that was open
	if iv := hv.issue; hv.screen == screenIssue && iv != nil {
		if iv.id == a.ids[0] {
			return tea.Batch(cmds...)
		}
		trail = append(slices.Clone(iv.trail), iv.id)
	}
	return tea.Batch(append(cmds, m.openIssueTrail(a.ids[0], trail))...)
}

// clean removes control characters (C0, DEL, C1), which could otherwise
// smuggle escape sequences into the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// unreadTotal counts unread issues across every host, for the window title.
func (m *Model) unreadTotal() int {
	n := 0
	for _, hv := range m.hosts {
		n += hv.list.unreadCount()
	}
	return n
}
