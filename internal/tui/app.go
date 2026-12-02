// Package tui is the interactive terminal UI.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/whleucka/mantis-tui/internal/config"
	"github.com/whleucka/mantis-tui/internal/editor"
	"github.com/whleucka/mantis-tui/internal/graphics"
	"github.com/whleucka/mantis-tui/internal/mantis"
)

// Options configure the TUI.
type Options struct {
	Config       *config.Config
	Hosts        []config.Host
	Initial      *config.Host // nil shows the host picker first
	NewSession   func(config.Host) *Session
	SaveLastHost func(name string) error
	OpenURL      func(url string) error
	Seen         *config.Seen // read state; nil keeps it in memory only
	Notify       bool         // send new-issue alerts as terminal notifications
	Kitty        bool         // the terminal is kitty: alerts use OSC 99, and a click opens the issue
	// RunInPane runs a shell command in a new kitty window named label
	// ("" leaves it unnamed); nil when kitty remote control isn't available.
	RunInPane func(ctx context.Context, command, label string) error
	// IssueCommand is the shell command that runs mantis-tui on one issue,
	// for opening it in a new pane; nil when there is none.
	IssueCommand func(host string, id int) string
	// Issue, when set, opens that issue on the Initial host at start, for an
	// instance in a pane of its own: it leaves the other hosts alone and
	// quits when backing out of the issue.
	Issue int
	// FilesDir caches downloaded attachments; OpenFile hands one to the
	// desktop's default application and OpenFolder opens an issue's folder
	// of them in the file manager.
	FilesDir   string
	OpenFile   func(path string) error
	OpenFolder func(dir string) error
	// ShowImage shows an image in the terminal; nil when it can't.
	ShowImage ImageShower
	// Clipboard returns the image in the clipboard, or nil.
	Clipboard func(context.Context) *mantis.FileUpload
	// InlineImages asks the terminal at startup whether it can draw
	// thumbnails in the issue view.
	InlineImages bool
	// Lists keeps each host's last list, shown at once on the next start
	// while the real load runs; nil keeps nothing.
	Lists *config.Lists
}

// screen is what fills the main area for the current host.
type screen int

const (
	screenList screen = iota
	screenIssue
	screenCreate
)

// hostView is the per-host UI state, kept while switching hosts.
type hostView struct {
	sess   *Session
	screen screen
	list   *listModel
	issue  *issueModel // set while screen == screenIssue
	create *createForm // set while screen == screenCreate
}

func (hv *hostView) context() string {
	if hv.screen == screenIssue && hv.issue != nil {
		return hv.issue.context()
	}
	if hv.screen == screenCreate && hv.create != nil {
		return hv.create.context()
	}
	return hv.list.context()
}

// handleMsg routes a host-scoped result to the part of the UI that asked.
func (hv *hostView) handleMsg(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case issueLoadedMsg:
		if hv.issue == nil {
			if !msg.silent {
				m.stopLoading()
			}
			return nil
		}
		return hv.issue.handleMsg(m, msg)
	case patchedMsg:
		if msg.batch == m.batchID {
			m.batchID = 0
		}
		cmds := []tea.Cmd{hv.list.applyPatched(m, msg), m.markPatchedSeen(hv.sess.Host.Name, msg.updated)}
		if hv.issue != nil {
			if _, ok := msg.updated[hv.issue.id]; ok {
				cmds = append(cmds, hv.issue.fetch(true))
			}
		}
		return tea.Batch(cmds...)
	case deletedMsg:
		return hv.list.removeDeleted(m, msg)
	case createSetMsg:
		if hv.create != nil {
			return hv.create.set(m, msg)
		}
		return nil
	case createRevalidateMsg:
		if hv.create != nil {
			return hv.create.revalidate(msg)
		}
		return nil
	case createClipMsg:
		if hv.create == msg.form && msg.form.attach.clip == nil {
			msg.form.attach.setClip(msg.clip)
		}
		return nil
	case createdMsg:
		if hv.create == nil {
			return nil
		}
		created := msg.issue != nil && msg.issue.ID != 0
		if msg.err != nil && !created {
			hv.create.errText = m.redact(msg.err.Error())
			return nil
		}
		hv.create.close(m)
		hv.list.known[msg.issue.ID] = true // your own issue is not news
		if m.cur != hv {
			return hv.list.load(m, msg.issue.ID, false, true)
		}
		status := infoCmd(hv.sess.Host.Name, fmt.Sprintf("#%d created%s", msg.issue.ID, withFiles(msg.files)))
		if msg.err != nil { // created, but not all of its files
			status = errCmd(hv.sess.Host.Name, msg.err)
		}
		return tea.Batch(hv.list.load(m, msg.issue.ID, false, true), m.openIssue(msg.issue.ID), status)
	case refreshTickMsg:
		if msg.target == "issue" {
			if hv.issue == nil {
				return nil
			}
			return hv.issue.onTick(m, msg)
		}
		return hv.list.onTick(m, msg)
	}
	return hv.list.handleMsg(m, msg)
}

// modal is an overlay that captures keys until it closes.
type modal interface {
	update(tea.KeyPressMsg) (cmd tea.Cmd, done bool)
	view(width, height int) string
}

// Model is the root Bubble Tea model.
type Model struct {
	opts   Options
	keys   keymap
	width  int
	height int

	hosts map[string]*hostView
	cur   *hostView

	modal      modal
	editing    bool // an external $EDITOR owns the terminal
	execEditor func(*editor.Session, func(error) tea.Msg) tea.Cmd
	chord      chord
	status     status
	spin       spinner.Model
	loading    int

	batchSeq int // last batch started
	batchID  int // batch whose progress is shown; 0 when none

	previewDelay time.Duration // cursor rest time before the preview fetches
	seen         *config.Seen
	now          func() time.Time // clock for double clicks
	clipboard    func(string) tea.Cmd
	img          inlineImages  // thumbnails in the issue view
	code         *chroma.Style // <pre> highlighting; follows the background on "auto"

	alerts   map[string]alert // sent kitty notifications by id, for clicks
	alertSeq int
}

// Messages. Anything tied to a host carries its name so responses that
// arrive after a host switch are dropped.
type (
	hostChosenMsg struct{ name string }
	errMsg        struct {
		host string
		err  error
	}
	infoMsg struct {
		host string
		text string
	}
	saveHostFailedMsg struct{ err error }
)

// New builds the root model.
func New(opts Options) *Model {
	seen := opts.Seen
	if seen == nil {
		seen = config.NewSeen("")
	}
	m := &Model{
		seen:         seen,
		opts:         opts,
		keys:         defaultKeymap(),
		hosts:        map[string]*hostView{},
		spin:         spinner.New(spinner.WithSpinner(spinner.MiniDot)),
		execEditor:   defaultExecEditor,
		previewDelay: previewDelay,
		now:          time.Now,
		clipboard:    tea.SetClipboard,
		img:          newInlineImages(),
		alerts:       map[string]alert{},
	}
	m.code = codeStyle(m.codeTheme(), false)
	return m
}

// codeTheme is the configured code_theme.
func (m *Model) codeTheme() string {
	if m.opts.Config == nil {
		return "auto"
	}
	return m.opts.Config.Issue.CodeTheme
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	var query tea.Cmd
	if m.opts.InlineImages {
		query = tea.Raw(graphics.Query())
	}
	if t := m.codeTheme(); t == "" || t == "auto" {
		query = tea.Batch(query, tea.RequestBackgroundColor)
	}
	if m.opts.Initial != nil {
		cmd := m.selectHost(m.opts.Initial.Name)
		if m.opts.Issue > 0 && m.cur != nil {
			cmd = tea.Batch(cmd, m.openIssue(m.opts.Issue))
		}
		return tea.Batch(query, cmd)
	}
	m.modal = m.hostPicker()
	return query
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	_, cmd := m.update(msg)
	// Any message may have moved the cursor or changed the list, so check
	// whether the preview needs a different issue.
	if m.cur != nil {
		cmd = tea.Batch(cmd, m.cur.list.syncPreview(m))
	}
	return m, cmd
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.cur != nil && m.cur.issue != nil {
			m.cur.issue.render(m)
		}
		return m, nil

	case tea.BackgroundColorMsg:
		if t := m.codeTheme(); t == "" || t == "auto" {
			m.code = codeStyle(t, !msg.IsDark())
			if m.cur != nil && m.cur.issue != nil {
				m.cur.issue.render(m)
			}
		}
		return m, nil

	case tea.KeyPressMsg:
		return m, m.handleKey(msg)

	case tea.MouseClickMsg, tea.MouseWheelMsg:
		return m, m.onMouse(msg.(tea.MouseMsg))

	case chordTimeoutMsg:
		m.chord.timeout(msg.gen)
		return m, nil

	case spinner.TickMsg:
		if m.loading == 0 {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case hostChosenMsg:
		return m, m.selectHost(msg.name)

	case doneMsg:
		m.stopLoading()
		if msg.inner == nil {
			return m, nil
		}
		return m.update(msg.inner)

	case editorDoneMsg:
		return m, m.onEditorDone(msg)
	case noteAddedMsg:
		return m, m.onNoteAdded(msg)
	case noteDeletedMsg:
		return m, m.onNoteDeleted(msg)
	case fieldEditedMsg:
		return m, m.onFieldEdited(msg)
	case fileReadyMsg:
		return m, m.onFileReady(msg)
	case imageShownMsg:
		return m, m.onImageShown(msg)
	case thumbReadyMsg:
		return m, m.onThumbReady(msg)
	case tea.RawMsg:
		if s, ok := msg.Msg.(thumbSent); ok {
			m.onThumbSent(s)
		}
		return m, nil
	case uv.KittyGraphicsEvent, uv.CellSizeEvent, uv.PixelSizeEvent:
		return m, m.onTerminalReply(msg)
	case uv.UnknownOscEvent:
		if id, ok := clickedAlert(string(msg)); ok {
			return m, m.onAlertClicked(id)
		}
		return m, nil

	case batchProgressMsg:
		if msg.batch != m.batchID || !m.isCurrent(msg.host) {
			return m, nil
		}
		m.status.info(fmt.Sprintf("%s… %d/%d", msg.label, msg.done, msg.total))
		return m, msg.next

	case modalReadyMsg:
		if m.isCurrent(msg.host) && m.modal == nil {
			m.modal = msg.modal
			if o, ok := msg.modal.(interface{ opened(*Model) tea.Cmd }); ok {
				return m, o.opened(m)
			}
		}
		return m, nil

	case newIssuesMsg:
		return m, m.onNewIssues(msg)

	case paletteRunMsg:
		return m, msg.run(m)

	case seenFetchedMsg:
		return m, m.markSeen(msg.host, msg.issue)

	case seenSaveFailedMsg:
		m.status.err("could not save read state: " + msg.err.Error())
		return m, nil

	case saveHostFailedMsg:
		m.status.err("could not remember last host: " + msg.err.Error())
		return m, nil

	case errMsg:
		if m.isCurrent(msg.host) {
			m.status.err(m.redact(msg.err.Error()))
		}
		return m, nil

	case infoMsg:
		if m.isCurrent(msg.host) {
			m.status.info(msg.text)
		}
		return m, nil

	case filterChosenMsg:
		if hv := m.hosts[msg.host]; hv != nil {
			return m, hv.list.setFilter(m, msg.filter)
		}
		return m, nil
	}

	// Host-scoped results go to the host that asked for them, even if the
	// user has switched away since.
	if hm, ok := msg.(interface{ hostName() string }); ok {
		if hv := m.hosts[hm.hostName()]; hv != nil {
			return m, hv.handleMsg(m, msg)
		}
	}
	return m, nil
}

// busy reports that the user is in the middle of something an auto-refresh
// must not disturb.
func (m *Model) busy() bool { return m.modal != nil || m.editing }

func (m *Model) isCurrent(host string) bool { return m.cur != nil && m.cur.sess.Host.Name == host }

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if msg.String() == "ctrl+c" {
		return tea.Quit
	}
	if m.modal != nil {
		cmd, done := m.modal.update(msg)
		if done {
			m.modal = nil
			if m.cur == nil && cmd == nil {
				return tea.Quit // closed the startup host picker without choosing
			}
		}
		return cmd
	}
	if m.cur == nil {
		return nil
	}
	m.status.clear()
	if m.cur.screen == screenCreate && m.cur.create != nil {
		return m.cur.create.update(m, msg) // the form takes raw keys (typing)
	}

	a, waiting := m.chord.feed(msg.String(), m.bindings())
	if waiting {
		return m.chord.waitCmd()
	}
	if a == actJumpHost {
		return m.jumpHost(msg.String())
	}
	return m.dispatch(a)
}

// jumpHost switches to the Nth configured host for the digit key n.
func (m *Model) jumpHost(n string) tea.Cmd {
	i := int(n[0] - '1')
	if len(n) != 1 || i < 0 || i >= len(m.opts.Hosts) {
		m.status.info(fmt.Sprintf("no host %s (%d configured)", n, len(m.opts.Hosts)))
		return nil
	}
	if name := m.opts.Hosts[i].Name; name != m.cur.sess.Host.Name {
		return m.selectHost(name)
	}
	return nil
}

// stepIssue opens the next (dir 1) or previous (dir -1) issue in the list's
// order and moves the list cursor along, so going back lands on it.
func (m *Model) stepIssue(dir int) tea.Cmd {
	l, iv := m.cur.list, m.cur.issue
	rs := l.rows()
	pos := -1
	for i, r := range rs {
		if r.idx >= 0 && l.issues[r.idx].ID == iv.id {
			pos = i
		}
	}
	if pos < 0 {
		return infoCmd(m.cur.sess.Host.Name, fmt.Sprintf("#%d is not in the list", iv.id))
	}
	for i := pos + dir; i >= 0 && i < len(rs); i += dir {
		if rs[i].idx >= 0 {
			l.cursor = i
			l.scrollToCursor(m)
			return m.openIssue(l.issues[rs[i].idx].ID)
		}
	}
	if dir > 0 {
		return infoCmd(m.cur.sess.Host.Name, "last issue in the list")
	}
	return infoCmd(m.cur.sess.Host.Name, "first issue in the list")
}

// dispatch runs an action on the current screen, whether it came from a key
// or the command palette.
func (m *Model) dispatch(a action) tea.Cmd {
	if m.cur == nil {
		return nil
	}
	switch a {
	case "":
		return nil
	case actPalette:
		m.modal = m.newPalette()
		return nil
	case actSwitchHost:
		m.modal = m.hostPicker()
		return nil
	case actHelp:
		title := "Keys: issue list"
		if m.cur.screen == screenIssue {
			title = "Keys: issue view"
		}
		m.modal = newHelp(title, m.bindings())
		return nil
	}
	if m.cur.screen == screenIssue && m.cur.issue != nil {
		return m.cur.issue.handleAction(m, a)
	}
	return m.cur.list.handleAction(m, a)
}

func (m *Model) bindings() []binding {
	if m.cur != nil && m.cur.screen == screenIssue {
		return m.keys.issue
	}
	return m.keys.list
}

func (m *Model) hostPicker() *picker {
	opts := make([]pickerOption, len(m.opts.Hosts))
	for i, h := range m.opts.Hosts {
		opts[i] = pickerOption{label: h.Name, detail: h.URL, value: h.Name, current: m.cur != nil && m.cur.sess.Host.Name == h.Name}
	}
	return newPicker("Select a host", opts, func(o pickerOption) tea.Cmd {
		name := o.value.(string)
		return func() tea.Msg { return hostChosenMsg{name: name} }
	})
}

// selectHost makes name current, creating its state on first use, and
// remembers it as the last-used host.
func (m *Model) selectHost(name string) tea.Cmd {
	var host *config.Host
	for i := range m.opts.Hosts {
		if m.opts.Hosts[i].Name == name {
			host = &m.opts.Hosts[i]
		}
	}
	if host == nil {
		m.status.err(fmt.Sprintf("unknown host %q", name))
		return nil
	}

	hv, cmd := m.ensureHost(*host, false)
	cmds := []tea.Cmd{cmd, m.watchAll()}
	m.cur = hv
	m.chord = chord{}
	m.status.clear()

	if save := m.opts.SaveLastHost; save != nil {
		cmds = append(cmds, func() tea.Msg {
			if err := save(name); err != nil {
				return saveHostFailedMsg{err}
			}
			return nil
		})
	}
	return tea.Batch(cmds...)
}

// ensureHost returns host's view, creating it and starting its first load
// if needed. A background view loads without the spinner.
func (m *Model) ensureHost(host config.Host, background bool) (*hostView, tea.Cmd) {
	if hv, ok := m.hosts[host.Name]; ok {
		return hv, nil
	}
	sess := m.opts.NewSession(host)
	hv := &hostView{sess: sess, list: newListModel(m.opts.Config, sess, m.seen)}
	hv.list.now = func() time.Time { return m.now() }
	hv.list.lists = m.opts.Lists
	m.hosts[host.Name] = hv
	cmds := []tea.Cmd{hv.list.init(m, background)}
	if m.seen.Begin(host.Name, time.Now()) {
		cmds = append(cmds, m.saveSeen())
	}
	return hv, tea.Batch(cmds...)
}

// watchAll loads every other host in the background, so their new issues
// are noticed too. It needs auto-refresh to be on.
func (m *Model) watchAll() tea.Cmd {
	if m.opts.Config.List.AutoRefresh.Duration <= 0 || m.opts.Issue > 0 {
		return nil
	}
	var cmds []tea.Cmd
	for _, h := range m.opts.Hosts {
		if _, ok := m.hosts[h.Name]; !ok {
			_, cmd := m.ensureHost(h, true)
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

// startLoading shows the spinner until the matching stopLoading.
func (m *Model) startLoading() tea.Cmd {
	m.loading++
	if m.loading == 1 {
		return m.spin.Tick
	}
	return nil
}

func (m *Model) stopLoading() {
	if m.loading > 0 {
		m.loading--
	}
}

// openIssue switches the current host to the issue view for id.
func (m *Model) openIssue(id int) tea.Cmd { return m.openIssueTrail(id, nil) }

// openIssueTrail is openIssue for an issue reached from the issues in
// trail, which back walks through before the list.
func (m *Model) openIssueTrail(id int, trail []int) tea.Cmd {
	iv := newIssueModel(m.cur.sess, id, m.opts.Config.Issue.AutoRefresh.Duration)
	iv.trail = trail
	m.cur.issue, m.cur.screen = iv, screenIssue
	iv.render(m)
	return tea.Batch(iv.load(m), iv.scheduleRefresh())
}

// redact removes every configured token from text shown on screen.
func (m *Model) redact(s string) string {
	for _, h := range m.opts.Hosts {
		if h.Token != "" {
			s = strings.ReplaceAll(s, h.Token, "<redacted>")
		}
	}
	return s
}

// View implements tea.Model.
func (m *Model) View() tea.View {
	var body string
	switch {
	case m.cur == nil:
	case m.cur.screen == screenIssue && m.cur.issue != nil:
		body = m.cur.issue.view()
	case m.cur.screen == screenCreate && m.cur.create != nil:
		body = m.cur.create.view(m.width, max(m.height-1, 1))
	default:
		body = m.cur.list.view(m, m.width, max(m.height-1, 1))
	}
	body = lipgloss.NewStyle().Width(m.width).Height(max(m.height-1, 1)).MaxHeight(max(m.height-1, 1)).Render(body)
	content := body + "\n" + m.statusView()

	if m.modal != nil {
		if box := m.modal.view(m.width, m.height); box != "" {
			content = overlay(content, box, m.width, m.height)
		}
	}
	v := tea.NewView(content)
	v.AltScreen = true
	if m.opts.Config.UI.Mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	v.WindowTitle = "mantis-tui"
	if n := m.unreadTotal(); n > 0 {
		v.WindowTitle = fmt.Sprintf("(%d) mantis-tui", n)
	}
	return v
}

// overlay centers box on top of base.
func overlay(base, box string, width, height int) string {
	x, y := modalOrigin(box, width, height)
	baseLayer := lipgloss.NewLayer(base)
	boxLayer := lipgloss.NewLayer(box).X(x).Y(y).Z(1)
	return lipgloss.NewCompositor(baseLayer, boxLayer).Render()
}
