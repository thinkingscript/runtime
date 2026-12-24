package trace

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestNilRecorderRecordsNothing(t *testing.T) {
	var r *Recorder
	r.Event("run", map[string]any{"a": 1})
	r.Redact("secret-value", "env X")
	if r.Path() != "" || r.Close() != nil {
		t.Fatal("a nil recorder should do nothing")
	}
}

func TestEventsAreJSONLinesAndSecretsAreRedacted(t *testing.T) {
	r, err := Open(t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	r.Event("run", map[string]any{"args": []string{"NYC"}})
	r.Redact(`tok"en-12345`, "env API_KEY")
	r.Event("call", map[string]any{"name": "net.fetch", "args": []any{`https://x/?k=tok"en-12345`}})
	r.Close()

	data, _ := os.ReadFile(r.Path())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d: %s", len(lines), data)
	}
	for _, line := range lines {
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("not JSON: %s", line)
		}
		if ev["event"] == nil || ev["t"] == nil {
			t.Fatalf("missing t or event: %s", line)
		}
	}
	if strings.Contains(string(data), "en-12345") || !strings.Contains(lines[1], "[redacted env API_KEY]") {
		t.Fatalf("secret was not redacted: %s", lines[1])
	}
}

func TestOpenKeepsOnlyTheNewestRuns(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"20250101T000000.000Z-1.jsonl", "20250102T000000.000Z-1.jsonl", "20250103T000000.000Z-1.jsonl"} {
		os.WriteFile(dir+"/"+name, nil, 0600)
	}
	r, err := Open(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	runs := List(dir)
	if len(runs) != 2 || runs[1] != r.Path() || !strings.Contains(runs[0], "20250103") {
		t.Fatalf("kept the wrong runs: %v", runs)
	}
}

func TestClip(t *testing.T) {
	if Clip("short", 10) != "short" {
		t.Fatal("short strings are left alone")
	}
	got := Clip("ab€cd", 3) // € is 3 bytes starting at index 2
	if !strings.HasPrefix(got, "ab…[") {
		t.Fatalf("clipped inside a character: %q", got)
	}
}
