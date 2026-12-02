package tui

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/whleucka/mantis-tui/internal/mantis"
)

// recordNotifications turns terminal notifications on and returns the ones
// sent so far, as "title: body".
func recordNotifications(h *harness) func() []string {
	h.m.opts.Notify = true
	return func() []string { return append([]string(nil), h.notes...) }
}

func addIssue(h *harness, host string, id int, summary string, reporter int) {
	h.fakes[host].Issues[id] = mantis.Issue{ID: id, Summary: summary, Reporter: mantis.User{ID: reporter}, UpdatedAt: testNow}
}

func TestNewIssueNotifiesOnceAfterTheFirstLoad(t *testing.T) {
	h := refreshHarness(t, 3)
	notes := recordNotifications(h)
	if len(notes()) != 0 {
		t.Fatal("the first load must not notify")
	}
	addIssue(h, "alpha", 9, "Login broken", 7)
	h.listTick()
	got := notes()
	if len(got) != 1 || got[0] != "mantis-tui: 1 new on alpha: #9 Login broken" {
		t.Fatalf("notifications = %+v", got)
	}
	if !strings.Contains(lastLine(h.view()), "1 new: #9 Login broken") {
		t.Errorf("status = %q", lastLine(h.view()))
	}
	h.listTick()
	if len(notes()) != 1 {
		t.Error("an issue is only new once")
	}
}

func TestNotificationListsThreeAndCountsTheRest(t *testing.T) {
	h := refreshHarness(t, 1)
	notes := recordNotifications(h)
	for id := 10; id <= 14; id++ {
		addIssue(h, "alpha", id, "x", 7)
	}
	h.keys("R") // a manual refresh finds new issues too
	got := notes()
	if len(got) != 1 || !strings.HasPrefix(got[0], "mantis-tui: 5 new on alpha: ") || !strings.HasSuffix(got[0], "· and 2 more") {
		t.Errorf("notifications = %+v", got)
	}
}

func TestOwnIssuesAreNotNews(t *testing.T) {
	h := refreshHarness(t, 2)
	notes := recordNotifications(h)
	addIssue(h, "alpha", 9, "mine", 2) // the harness user is id 2
	h.listTick()
	if len(notes()) != 0 {
		t.Errorf("issues you reported are not news: %+v", notes())
	}
}

func TestCreatedIssueIsNotNews(t *testing.T) {
	h := createHarness(t)
	notes := recordNotifications(h)
	stubEditor(h, "body\n")
	h.keys("C")
	h.field("category")
	h.keys("enter", "b", "a", "c", "enter")
	h.field("summary")
	h.typeText("Made here")
	h.field("description")
	h.keys("e", "alt+enter")
	if h.m.cur.screen != screenIssue {
		t.Fatalf("precondition: the issue was created:\n%s", h.view())
	}
	h.keys("q", "R")
	if len(notes()) != 0 {
		t.Errorf("an issue you created is not news: %+v", notes())
	}
}

func TestFilterChangeIsNotNews(t *testing.T) {
	h := refreshHarness(t, 3)
	notes := recordNotifications(h)
	addIssue(h, "alpha", 9, "appears with the new filter", 7)
	h.keys("f", "a", "s", "s", "enter")
	if len(notes()) != 0 {
		t.Errorf("a new filter's first load is not news: %+v", notes())
	}
}

func TestBackgroundHostIsWatched(t *testing.T) {
	h := refreshHarness(t, 2)
	notes := recordNotifications(h)
	beta := h.m.hosts["beta"]
	if beta == nil || len(h.fakes["beta"].ListCalls) == 0 {
		t.Fatal("other hosts should load in the background")
	}
	if h.m.cur.sess.Host.Name != "alpha" || h.m.loading != 0 {
		t.Fatalf("background loads must not switch hosts or spin (loading %d)", h.m.loading)
	}
	h.keys("enter") // on alpha's issue view: lists still refresh
	addIssue(h, "beta", 50, "Over there", 7)
	h.send(refreshTickMsg{host: "beta", target: "list", gen: beta.list.tickGen})
	got := notes()
	if len(got) != 1 || !strings.HasPrefix(got[0], "mantis-tui: 1 new on beta: ") {
		t.Fatalf("notifications = %+v", got)
	}
	if !strings.Contains(lastLine(h.view()), "1 new on beta: #50 Over there") {
		t.Errorf("status = %q", lastLine(h.view()))
	}
}

func TestNoWatchingWithoutAutoRefresh(t *testing.T) {
	h := listHarness(t, 1, nil) // harness default: auto-refresh off
	if _, ok := h.m.hosts["beta"]; ok {
		t.Error("with auto-refresh off, other hosts are not loaded")
	}
}

func TestListRefreshesOutsideTheListScreen(t *testing.T) {
	h := refreshHarness(t, 2)
	h.keys("enter")
	before := len(h.fakes["alpha"].ListCalls)
	h.listTick()
	if len(h.fakes["alpha"].ListCalls) != before+1 {
		t.Error("the list should refresh while the issue view is open")
	}
}

func TestNotificationsOnAndOff(t *testing.T) {
	h := refreshHarness(t, 1)
	h.m.opts.Notify = true
	msg := h.m.notify(alert{}, "mantis-tui: 1 new on alpha", []string{"#9 evil\x1b]0;pwned\x07 \u009bsummary"})()
	raw, ok := msg.(tea.RawMsg)
	if !ok {
		t.Fatalf("terminal mode should write a raw sequence, got %T", msg)
	}
	seq := raw.Msg.(string)
	if !strings.HasPrefix(seq, "\x1b]9;mantis-tui: 1 new on alpha: #9 evil]0;pwned summary") || !strings.HasSuffix(seq, "\x07") {
		t.Errorf("OSC 9 sequence = %q", seq)
	}
	if strings.Count(seq, "\x1b") != 1 || strings.Count(seq, "\x07") != 1 || strings.ContainsRune(seq, '\u009b') {
		t.Errorf("control characters from the summary must be removed: %q", seq)
	}

	h.m.opts.Notify = false
	if h.m.notify(alert{}, "t", []string{"b"}) != nil {
		t.Error("off sends nothing")
	}
	addIssue(h, "alpha", 9, "still shown", 7)
	h.listTick()
	if !strings.Contains(lastLine(h.view()), "1 new: #9 still shown") {
		t.Errorf("off still shows the status message: %q", lastLine(h.view()))
	}
}

func TestWindowTitleCountsUnreadAcrossHosts(t *testing.T) {
	h := refreshHarness(t, 2)
	if got := h.m.View().WindowTitle; got != "mantis-tui" {
		t.Errorf("title = %q", got)
	}
	is := h.fakes["beta"].Issues[1]
	is.UpdatedAt = time.Now().Add(time.Hour)
	h.fakes["beta"].Issues[1] = is
	h.send(refreshTickMsg{host: "beta", target: "list", gen: h.m.hosts["beta"].list.tickGen})
	if got := h.m.View().WindowTitle; got != "(1) mantis-tui" {
		t.Errorf("title = %q, want the unread count from beta", got)
	}
}

// kittyAlert is one OSC 99 notification taken apart.
type kittyAlert struct{ id, meta, title, body string }

// recordKitty turns notifications on in kitty and returns the ones sent so
// far, decoded.
func recordKitty(t *testing.T, h *harness) func() []kittyAlert {
	h.m.opts.Notify, h.m.opts.Kitty = true, true
	return func() []kittyAlert {
		var out []kittyAlert
		for _, raw := range h.kitty {
			chunks := strings.Split(strings.TrimSuffix(raw, "\x1b\\"), "\x1b\\")
			if len(chunks) != 2 {
				t.Fatalf("want a title and a body chunk: %q", raw)
			}
			var a kittyAlert
			for _, c := range chunks {
				meta, payload, _ := strings.Cut(strings.TrimPrefix(c, "\x1b]99;"), ";")
				text, err := base64.StdEncoding.DecodeString(payload)
				if err != nil {
					t.Fatalf("payload is not base64: %q", c)
				}
				if strings.Contains(meta, "p=body") {
					a.body = string(text)
				} else {
					a.meta, a.title = meta, string(text)
				}
			}
			for _, kv := range strings.Split(a.meta, ":") {
				if v, ok := strings.CutPrefix(kv, "i="); ok {
					a.id = v
				}
			}
			out = append(out, a)
		}
		return out
	}
}

// click reports a notification as activated, the way kitty does.
func clickAlert(h *harness, id string) { h.send(uv.UnknownOscEvent("\x1b]99;i=" + id + ";\x1b\\")) }

func TestKittyNotificationHasTitleAndALinePerIssue(t *testing.T) {
	h := refreshHarness(t, 1)
	sent := recordKitty(t, h)
	for id := 10; id <= 14; id++ {
		addIssue(h, "alpha", id, "x\x1b]0;pwned\x07", 7)
	}
	h.keys("R")
	got := sent()
	if len(got) != 1 || len(h.notes) != 0 {
		t.Fatalf("kitty notifications = %+v, OSC 9 = %+v", got, h.notes)
	}
	a := got[0]
	if a.title != "mantis-tui: 5 new on alpha" {
		t.Errorf("title = %q", a.title)
	}
	lines := strings.Split(a.body, "\n")
	if len(lines) != 4 || lines[3] != "and 2 more" || !strings.HasPrefix(lines[0], "#1") {
		t.Errorf("body = %q", a.body)
	}
	if strings.ContainsAny(a.body, "\x1b\x07") {
		t.Errorf("control characters from summaries must be removed: %q", a.body)
	}
	if a.id == "" || !strings.Contains(a.meta, "a=focus,report") {
		t.Errorf("a click should focus and report back: %q", a.meta)
	}
}

func TestClickingAKittyNotificationOpensTheIssue(t *testing.T) {
	h := refreshHarness(t, 2)
	sent := recordKitty(t, h)
	h.keys("enter") // reading the first issue
	was := h.m.cur.issue.id
	addIssue(h, "alpha", 9, "Login broken", 7)
	h.listTick()
	clickAlert(h, sent()[0].id)
	if iv := h.m.cur.issue; h.m.cur.screen != screenIssue || iv.id != 9 {
		t.Fatalf("a click should open #9:\n%s", h.view())
	}
	h.keys("q")
	if iv := h.m.cur.issue; h.m.cur.screen != screenIssue || iv.id != was {
		t.Errorf("back should return to #%d", was)
	}
}

func TestClickingAKittyNotificationForSeveralShowsTheirList(t *testing.T) {
	h := refreshHarness(t, 2)
	sent := recordKitty(t, h)
	beta := h.m.hosts["beta"]
	addIssue(h, "beta", 50, "One", 7)
	addIssue(h, "beta", 51, "Two", 7)
	h.send(refreshTickMsg{host: "beta", target: "list", gen: beta.list.tickGen})
	clickAlert(h, sent()[0].id)
	if !h.m.isCurrent("beta") || h.m.cur.screen != screenList {
		t.Fatalf("a click should show beta's list:\n%s", h.view())
	}
	l := h.m.cur.list
	if r := l.rows()[l.cursor]; r.idx < 0 || l.issues[r.idx].ID != 51 {
		t.Errorf("the cursor should be on the first new issue, #51")
	}
}

func TestClickingAKittyNotificationWaitsForAnOpenDialog(t *testing.T) {
	h := refreshHarness(t, 1)
	sent := recordKitty(t, h)
	addIssue(h, "alpha", 9, "Login broken", 7)
	h.listTick()
	h.keys("?") // help is open
	clickAlert(h, sent()[0].id)
	if h.m.modal == nil || h.m.cur.screen != screenList {
		t.Fatal("a click must not close the dialog or switch screens")
	}
	if !strings.Contains(lastLine(h.view()), "#9 on alpha") {
		t.Errorf("status = %q", lastLine(h.view()))
	}
}

func TestOtherKittyRepliesAreNotClicks(t *testing.T) {
	for _, seq := range []string{
		"\x1b]99;i=mantis-tui-1:p=close;\x1b\\",
		"\x1b]99;p=?;a=focus\x1b\\",
		"\x1b]9;4;1\x07",
	} {
		if id, ok := clickedAlert(seq); ok {
			t.Errorf("%q read as a click on %q", seq, id)
		}
	}
	if id, ok := clickedAlert("\x1b]99;i=mantis-tui-7;\x1b\\"); !ok || id != "mantis-tui-7" {
		t.Errorf("click = %q, %v", id, ok)
	}
	h := refreshHarness(t, 1)
	clickAlert(h, "mantis-tui-99") // never sent
	if h.m.cur.screen != screenList {
		t.Error("an unknown notification opens nothing")
	}
}
