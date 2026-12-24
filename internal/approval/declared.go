package approval

import (
	"errors"
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// ErrDeclined is returned when the user turns down a thought's declared
// permissions and chooses not to run it.
var ErrDeclined = errors.New("permissions declined")

// Declared is what a thought says up front that it needs. It holds only
// things that mean the same on every machine: hosts, the names of environment
// variables, and programs. Paths are a property of one machine and are never
// declared; they are asked for as they come up.
type Declared struct {
	Net  []string
	Env  []string
	Exec []string
}

type declaredItem struct{ kind, value string }

// pending lists the declared permissions no policy has settled yet. A
// declaration can't override an existing decision, and one broad enough to
// mean "everything" is dropped: those must be granted by hand.
func (a *Approver) pending(d Declared) []declaredItem {
	var items []declaredItem
	seen := map[declaredItem]bool{}
	add := func(kind, value string, settled bool) {
		value = strings.TrimSpace(value)
		item := declaredItem{kind, value}
		if value == "" || settled || seen[item] {
			return
		}
		seen[item] = true
		items = append(items, item)
	}
	for _, host := range d.Net {
		tooBroad := host == "*" || (strings.HasPrefix(host, "*.") && !strings.Contains(host[2:], "."))
		settled := a.thoughtPolicy.Net.Hosts.MatchHost(host) != nil || a.globalPolicy.Net.Hosts.MatchHost(host) != nil
		add("net", host, tooBroad || settled)
	}
	for _, name := range d.Env {
		tooBroad := strings.HasPrefix(name, "*")
		settled := a.thoughtPolicy.Env.MatchEnv(name) != nil || a.globalPolicy.Env.MatchEnv(name) != nil
		add("env", name, tooBroad || settled)
	}
	for _, command := range d.Exec {
		settled := a.thoughtPolicy.Exec.MatchExec(command) != nil || a.globalPolicy.Exec.MatchExec(command) != nil
		add("exec", command, settled)
	}
	return items
}

// ApproveDeclared shows everything a thought declares that isn't settled yet
// and asks once. Approving writes the lot to the thought's policy. Choosing
// to be asked one at a time changes nothing. It returns ErrDeclined when the
// user chooses not to run the thought. When nobody can be asked it does
// nothing, and each use is then denied as it comes up.
func (a *Approver) ApproveDeclared(d Declared) error {
	items := a.pending(d)
	if len(items) == 0 || !a.canPrompt() {
		return nil
	}

	lock, err := acquirePromptLock()
	if err != nil {
		return fmt.Errorf("acquiring prompt lock: %w", err)
	}
	defer releasePromptLock(lock)

	fmt.Fprintf(os.Stderr, "\n  %s %s  %s\n\n",
		markerStyle.Render("◆"),
		opStyle.Render("PERMISSIONS"),
		detailStyle.Render("this thought asks for:"))
	descriptions := map[string]string{
		"net":  "connect to",
		"env":  "read the variable",
		"exec": "run the program",
	}
	for _, item := range items {
		fmt.Fprintf(os.Stderr, "    %s  %s\n",
			unselectedStyle.Render(fmt.Sprintf("%-17s", descriptions[item.kind])),
			detailStyle.Render(truncate(item.value, 120)))
	}

	opts := []tea.ProgramOption{tea.WithOutput(os.Stderr)}
	if a.ttyInput != nil {
		opts = append(opts, tea.WithInput(a.ttyInput))
	}
	final, err := tea.NewProgram(menuModel{options: []string{"Allow all of these", "Ask me one at a time", "Don't run"}}, opts...).Run()
	if err != nil {
		return err
	}
	switch m := final.(menuModel); {
	case m.cancelled:
		os.Exit(130)
	case m.cursor == 0:
		for _, item := range items {
			switch item.kind {
			case "net":
				a.thoughtPolicy.AddHostEntry(item.value, ApprovalAllow, SourceDeclared)
			case "env":
				a.thoughtPolicy.AddEnvEntry(item.value, ApprovalAllow, SourceDeclared)
			case "exec":
				a.thoughtPolicy.AddExecEntry(item.value, ApprovalAllow, SourceDeclared)
			}
		}
		a.saveThoughtPolicy()
	case m.cursor == 2:
		return ErrDeclined
	}
	return nil
}

// menuModel is a numbered list the user picks one entry from.
type menuModel struct {
	options   []string
	cursor    int
	done      bool
	cancelled bool
}

func (m menuModel) Init() tea.Cmd { return nil }

func (m menuModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	switch s := key.String(); s {
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.options)-1 {
			m.cursor++
		}
	case "enter", " ":
		m.done = true
		return m, tea.Quit
	case "ctrl+c", "esc":
		m.done, m.cancelled = true, true
		return m, tea.Quit
	default:
		if len(s) == 1 && s[0] >= '1' && int(s[0]-'1') < len(m.options) {
			m.cursor, m.done = int(s[0]-'1'), true
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m menuModel) View() string {
	if m.done {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n")
	for i, option := range m.options {
		if i == m.cursor {
			fmt.Fprintf(&b, "%s %s %s\n", selectedStyle.Render("❯"), numberStyle.Render(fmt.Sprint(i+1)), commandStyle.Render(option))
		} else {
			fmt.Fprintf(&b, "  %s %s\n", unselectedStyle.Render(fmt.Sprint(i+1)), unselectedStyle.Render(option))
		}
	}
	return b.String()
}
