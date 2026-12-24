package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thinkingscript/cli/internal/trace"
)

func tracedRun(t *testing.T, cfg Config, code string) (string, error, []map[string]any) {
	t.Helper()
	rec, err := trace.Open(t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Trace = rec
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, runErr := sb.Run(context.Background(), code)
	rec.Close()

	data, _ := os.ReadFile(rec.Path())
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	return result, runErr, events
}

func TestTraceRecordsCallsLogsAndErrors(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0600)
	cfg := Config{AllowedPaths: []string{dir}, WritablePaths: []string{dir}, WorkDir: dir, Stdin: "piped"}

	result, err, events := tracedRun(t, cfg, `
		var text = fs.readFile("a.txt");
		console.log("read", text);
		var caught = "";
		try { fs.readFile("missing.txt"); } catch (e) { caught = String(e); }
		fs.writeBytes("b.bin", new Uint8Array([1, 2, 3]));
		process.stdout.write("");
		text + ":" + process.stdin + ":" + (caught.indexOf("not found") >= 0);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if result != "hello:piped:true" {
		t.Fatalf("tracing changed what the script sees: %q", result)
	}

	var names []string
	for _, ev := range events {
		switch ev["event"] {
		case "call":
			names = append(names, ev["name"].(string))
			switch ev["name"] {
			case "fs.readFile":
				if ev["error"] == nil && ev["result"] != "hello" {
					t.Fatalf("readFile result not recorded: %v", ev)
				}
			case "fs.writeBytes":
				if args := ev["args"].([]any); args[1] != "<3 bytes>" {
					t.Fatalf("bytes should be recorded as a size: %v", args)
				}
			}
		case "log":
			names = append(names, "log")
		case "stdout":
			names = append(names, "stdout")
		}
	}
	want := "fs.readFile log fs.readFile fs.writeBytes stdout"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("events:\n got %s\nwant %s", got, want)
	}
	if events[2]["error"] == nil {
		t.Fatalf("the failed read should carry its error: %v", events[2])
	}
}

func TestTraceKeepsResumeAndRedactsEnv(t *testing.T) {
	t.Setenv("TS_TRACE_SECRET", "hunter2-hunter2")
	dir := t.TempDir()
	cfg := Config{AllowedPaths: []string{dir}, WorkDir: dir}

	_, err, events := tracedRun(t, cfg, `
		var key = env.get("TS_TRACE_SECRET");
		console.log("key is " + key);
		agent.resume("need help");
	`)
	var resume *ResumeError
	if !errors.As(err, &resume) || resume.Context != "need help" {
		t.Fatalf("agent.resume must still hand over: %v", err)
	}
	raw, _ := json.Marshal(events)
	if strings.Contains(string(raw), "hunter2") {
		t.Fatalf("env value leaked into the transcript: %s", raw)
	}
	if !strings.Contains(string(raw), "[redacted env TS_TRACE_SECRET]") {
		t.Fatalf("expected a redaction marker: %s", raw)
	}
}
