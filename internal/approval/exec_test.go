package approval

import (
	"path/filepath"
	"testing"
)

// newTestApprover has no terminal, so anything not already in a policy is denied.
func newTestApprover(t *testing.T) (*Approver, string) {
	t.Helper()
	dir := t.TempDir()
	a := NewApprover(dir, filepath.Join(dir, "global-policy.json"))
	a.isTTY = false
	return a, dir
}

func TestApproveExec(t *testing.T) {
	a, _ := newTestApprover(t)
	a.thoughtPolicy.AddExecEntry("git", ApprovalAllow, SourceCLI)
	a.thoughtPolicy.AddExecEntry("rm", ApprovalDeny, SourceCLI)
	a.globalPolicy.AddExecEntry("ffmpeg", ApprovalAllow, SourceConfig)

	tests := []struct {
		command string
		want    bool
	}{
		{"git", true},
		{"ffmpeg", true},         // allowed for every thought
		{"rm", false},            // explicitly denied
		{"curl", false},          // never approved, and nobody to ask
		{"/tmp/evil/git", false}, // approving "git" by name doesn't cover another file called git
		{"gi", false},            // no prefix or wildcard matching
	}
	for _, tt := range tests {
		got, err := a.ApproveExec(tt.command, "/usr/bin/"+tt.command)
		if err != nil {
			t.Errorf("ApproveExec(%q) error = %v", tt.command, err)
		}
		if got != tt.want {
			t.Errorf("ApproveExec(%q) = %v, want %v", tt.command, got, tt.want)
		}
	}
}

func TestExecPolicySurvivesSaveAndOldFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.json")
	p := NewPolicy()
	p.AddExecEntry("git", ApprovalAllow, SourceDeclared)
	if err := p.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if e := loaded.Exec.MatchExec("git"); e == nil || e.Approval != ApprovalAllow || e.Source != SourceDeclared {
		t.Errorf("exec entry after reload = %+v, want git allowed", e)
	}

	// A policy file written before programs existed has no exec section, and
	// must not read as "allow".
	a, _ := newTestApprover(t)
	a.thoughtPolicy = &Policy{Version: 1}
	if ok, _ := a.ApproveExec("git", "/usr/bin/git"); ok {
		t.Error("a policy with no exec section allowed a program")
	}
}

// Unattended means a terminal being present changes nothing: no prompt, deny.
func TestUnattendedNeverPrompts(t *testing.T) {
	a, _ := newTestApprover(t)
	a.isTTY = true // a prompt here would hang the test
	a.SetUnattended(true)
	a.thoughtPolicy.AddHostEntry("api.example.com", ApprovalAllow, SourceCLI)

	if ok, err := a.ApproveNet("api.example.com"); !ok || err != nil {
		t.Errorf("pre-approved host = %v, %v; want allowed", ok, err)
	}
	if ok, _ := a.ApproveNet("other.example.com"); ok {
		t.Error("unapproved host was allowed")
	}
	if ok, _ := a.ApproveEnvRead("SECRET"); ok {
		t.Error("unapproved env var was allowed")
	}
	if ok, _ := a.ApproveExec("git", "/usr/bin/git"); ok {
		t.Error("unapproved program was allowed")
	}
	if ok, _ := a.ApprovePath("write", "/somewhere/else"); ok {
		t.Error("unapproved path was allowed")
	}
	if _, err := a.PromptInput("name?", "x"); err == nil {
		t.Error("input.prompt answered with nobody there")
	}
	if err := a.ApproveDeclared(Declared{Net: []string{"new.example.com"}}); err != nil {
		t.Errorf("ApproveDeclared() error = %v, want it to do nothing", err)
	}
	if a.thoughtPolicy.Net.Hosts.MatchHost("new.example.com") != nil {
		t.Error("a declared permission was granted with nobody there to approve it")
	}
}

func TestPendingDeclaredPermissions(t *testing.T) {
	a, _ := newTestApprover(t)
	a.thoughtPolicy.AddHostEntry("api.github.com", ApprovalAllow, SourcePrompt)
	a.thoughtPolicy.AddEnvEntry("OLD_DENIED", ApprovalDeny, SourcePrompt)
	a.globalPolicy.AddExecEntry("git", ApprovalAllow, SourceConfig)

	got := a.pending(Declared{
		Net: []string{
			"api.github.com",  // already allowed
			"api.weather.gov", // new
			"api.weather.gov", // duplicate
			"*",               // everything: never grantable by declaration
			"*.com",           // a whole TLD: same
			"*.example.com",   // a real wildcard
			"  ",
		},
		Env:  []string{"GITHUB_TOKEN", "OLD_DENIED", "*", "AWS_*"},
		Exec: []string{"git", "ffmpeg"},
	})

	want := []declaredItem{
		{"net", "api.weather.gov"},
		{"net", "*.example.com"},
		{"env", "GITHUB_TOKEN"},
		{"env", "AWS_*"},
		{"exec", "ffmpeg"},
	}
	if len(got) != len(want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("pending[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
