package sandbox

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func run(t *testing.T, cfg Config, code string) (string, error) {
	t.Helper()
	sb, err := New(cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return sb.Run(context.Background(), code)
}

func allowExec(allowed ...string) func(string, string) (bool, error) {
	return func(command, _ string) (bool, error) {
		for _, a := range allowed {
			if a == command {
				return true, nil
			}
		}
		return false, nil
	}
}

func skipWithoutUnixTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX programs")
	}
}

func TestExecRun(t *testing.T) {
	skipWithoutUnixTools(t)
	dir := t.TempDir()
	cfg := Config{WorkDir: dir, AllowedPaths: []string{dir}, ApproveExec: allowExec("echo", "cat", "sh", "pwd")}

	got, err := run(t, cfg, `var r = exec.run("echo", ["hello", "$HOME", "*", "; rm -rf /"]); r.code + "|" + r.stdout`)
	if err != nil {
		t.Fatalf("exec.run error = %v", err)
	}
	// No shell: every argument arrives exactly as written.
	if want := "0|hello $HOME * ; rm -rf /\n"; got != want {
		t.Errorf("echo result = %q, want %q", got, want)
	}

	got, err = run(t, cfg, `exec.run("cat", [], {stdin: "piped in"}).stdout`)
	if err != nil || got != "piped in" {
		t.Errorf("stdin result = %q, %v; want the piped text", got, err)
	}

	got, err = run(t, cfg, `var r = exec.run("sh", ["-c", "echo oops >&2; exit 3"]); r.code + "|" + r.stderr`)
	if err != nil || got != "3|oops\n" {
		t.Errorf("failing program = %q, %v; want exit code and stderr returned, not thrown", got, err)
	}

	got, err = run(t, cfg, `exec.run("pwd").stdout.trim()`)
	real, _ := filepath.EvalSymlinks(dir)
	if err != nil || got != real {
		t.Errorf("cwd = %q, %v; want the working directory %q", got, err, real)
	}
}

func TestExecRunNeedsApproval(t *testing.T) {
	skipWithoutUnixTools(t)
	dir := t.TempDir()

	_, err := run(t, Config{WorkDir: dir, ApproveExec: allowExec("echo")}, `exec.run("cat", ["/etc/passwd"])`)
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("unapproved program: error = %v, want denied", err)
	}

	_, err = run(t, Config{WorkDir: dir}, `exec.run("echo", ["hi"])`)
	if err == nil {
		t.Error("a sandbox with no approval handler ran a program")
	}

	// Approval of the name "echo" must not carry over to a file the script
	// points at by path.
	fake := filepath.Join(dir, "echo")
	os.WriteFile(fake, []byte("#!/bin/sh\necho pwned\n"), 0755)
	_, err = run(t, Config{WorkDir: dir, ApproveExec: allowExec("echo")}, `exec.run(`+"`"+fake+"`"+`, [])`)
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("program by path: error = %v, want denied", err)
	}
	_, err = run(t, Config{WorkDir: dir, ApproveExec: allowExec("echo")}, `exec.run("./echo", [])`)
	if err == nil || !strings.Contains(err.Error(), "relative") {
		t.Errorf("relative path: error = %v, want it refused", err)
	}

	_, err = run(t, Config{WorkDir: dir, ApproveExec: allowExec("definitely-not-installed-xyz")}, `exec.run("definitely-not-installed-xyz")`)
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("missing program: error = %v, want a not-installed message", err)
	}
}

func TestExecRunKeepsCredentialsFromPrograms(t *testing.T) {
	skipWithoutUnixTools(t)
	t.Setenv("OPENAI_API_KEY", "sk-secret")
	t.Setenv("THINKINGSCRIPT__OPENROUTER__API_KEY", "sk-or-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("HARMLESS_SETTING", "visible")

	got, err := run(t, Config{WorkDir: t.TempDir(), ApproveExec: allowExec("env")}, `exec.run("env").stdout`)
	if err != nil {
		t.Fatalf("exec.run error = %v", err)
	}
	if strings.Contains(got, "secret") {
		t.Error("a program run by a thought could see the model credentials")
	}
	if !strings.Contains(got, "HARMLESS_SETTING=visible") {
		t.Error("the rest of the environment should still be inherited")
	}
}

func TestExecRunTimeout(t *testing.T) {
	skipWithoutUnixTools(t)
	_, err := run(t, Config{WorkDir: t.TempDir(), ApproveExec: allowExec("sleep")}, `exec.run("sleep", ["5"], {timeout: 100})`)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("error = %v, want a timeout", err)
	}
}

func TestBinaryFiles(t *testing.T) {
	dir := t.TempDir()
	// Bytes that are not valid UTF-8, which the text API would mangle.
	original := []byte{0x00, 0xff, 0xfe, 0x89, 'P', 'N', 'G', 0x80}
	os.WriteFile(filepath.Join(dir, "in.bin"), original, 0644)
	cfg := Config{WorkDir: dir, AllowedPaths: []string{dir}, WritablePaths: []string{dir}}

	got, err := run(t, cfg, `
		var b = fs.readBytes("in.bin");
		fs.writeBytes("copy.bin", b);
		fs.writeBytes("made.bin", [1, 2, 255]);
		(b instanceof Uint8Array) + "|" + b.length + "|" + b[1]`)
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	if got != "true|8|255" {
		t.Errorf("readBytes = %q, want a Uint8Array of 8 bytes", got)
	}
	if copied, _ := os.ReadFile(filepath.Join(dir, "copy.bin")); !bytes.Equal(copied, original) {
		t.Errorf("round trip = %v, want %v", copied, original)
	}
	if made, _ := os.ReadFile(filepath.Join(dir, "made.bin")); !bytes.Equal(made, []byte{1, 2, 255}) {
		t.Errorf("writeBytes from an array = %v", made)
	}

	if _, err := run(t, cfg, `fs.writeBytes("x.bin", "a string")`); err == nil {
		t.Error("writeBytes accepted a string")
	}
	// Bytes obey the same sandbox as text.
	if _, err := run(t, Config{WorkDir: dir, AllowedPaths: []string{dir}}, `fs.writeBytes("nope.bin", [1])`); err == nil {
		t.Error("writeBytes wrote outside the writable paths")
	}
	if _, err := run(t, cfg, `fs.readBytes("/etc/hosts")`); err == nil {
		t.Error("readBytes read outside the sandbox")
	}
}

func TestAgentAsk(t *testing.T) {
	dir := t.TempDir()
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0}
	os.WriteFile(filepath.Join(dir, "shot.png"), png, 0644)
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# notes"), 0644)
	os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte("%PDF-1.7 ..."), 0644)
	os.WriteFile(filepath.Join(dir, "blob.zip"), []byte{'P', 'K', 3, 4, 0xff, 0xfe, 0x00}, 0644)

	var gotPrompt string
	var gotFiles []File
	cfg := Config{WorkDir: dir, AllowedPaths: []string{dir},
		Ask: func(_ context.Context, prompt string, files []File) (string, error) {
			gotPrompt, gotFiles = prompt, files
			return "a cat", nil
		}}

	got, err := run(t, cfg, `agent.ask("what is this?", {files: ["shot.png", "notes.md", "doc.pdf"]}) + "!"`)
	if err != nil {
		t.Fatalf("agent.ask error = %v", err)
	}
	if got != "a cat!" || gotPrompt != "what is this?" {
		t.Errorf("answer %q for prompt %q; want the model's answer returned to the script, which keeps running", got, gotPrompt)
	}
	wantTypes := []string{"image/png", "text/plain", "application/pdf"}
	if len(gotFiles) != 3 {
		t.Fatalf("files = %+v, want 3", gotFiles)
	}
	for i, want := range wantTypes {
		if gotFiles[i].MediaType != want {
			t.Errorf("file %s type = %q, want %q", gotFiles[i].Name, gotFiles[i].MediaType, want)
		}
	}
	if !bytes.Equal(gotFiles[0].Data, png) {
		t.Error("image bytes were altered on the way to the model")
	}

	if _, err := run(t, cfg, `agent.ask("?", {files: ["blob.zip"]})`); err == nil || !strings.Contains(err.Error(), "can't read") {
		t.Errorf("zip file: error = %v, want a clear unsupported-type error", err)
	}
	if _, err := run(t, cfg, `agent.ask("?", {files: ["/etc/hosts"]})`); err == nil {
		t.Error("agent.ask showed the model a file from outside the sandbox")
	}
	if _, err := run(t, Config{WorkDir: dir}, `agent.ask("hi")`); err == nil {
		t.Error("agent.ask worked with no model attached")
	}
}
