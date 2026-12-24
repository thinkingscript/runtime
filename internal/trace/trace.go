// Package trace records what one run of a thought did, as a transcript another
// program can read: one JSON object per line, in the order things happened.
package trace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Limits on what one event keeps, so a transcript stays a readable size.
const (
	MaxInput  = 256 << 10 // stdin and stdout of the run
	MaxDetail = 8 << 10   // code, call arguments and results, model text
)

// DefaultKeep is how many transcripts a thought keeps.
const DefaultKeep = 20

// Recorder appends events to one run's transcript. A nil Recorder records
// nothing, so callers never have to check whether recording is on.
type Recorder struct {
	mu      sync.Mutex
	f       *os.File
	path    string
	start   time.Time
	secrets []secret
}

type secret struct{ escaped, label string }

// Open starts a transcript in dir and removes the oldest ones so that at most
// keep remain.
func Open(dir string, keep int) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	now := time.Now()
	name := fmt.Sprintf("%s-%d.jsonl", now.UTC().Format("20060102T150405.000Z"), os.Getpid())
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	runs := List(dir)
	for len(runs) > keep {
		os.Remove(runs[0])
		runs = runs[1:]
	}
	return &Recorder{f: f, path: path, start: now}, nil
}

// List returns the transcripts in dir, oldest first.
func List(dir string) []string {
	runs, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	sort.Strings(runs)
	return runs
}

// Path is where the transcript is being written.
func (r *Recorder) Path() string {
	if r == nil {
		return ""
	}
	return r.path
}

// Redact makes every later event show label in place of value. It is for
// secrets the run read, such as environment variables.
func (r *Recorder) Redact(value, label string) {
	if r == nil || len(value) < 6 {
		return
	}
	quoted, err := json.Marshal(value)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.secrets = append(r.secrets, secret{escaped: string(quoted[1 : len(quoted)-1]), label: label})
}

// Event appends one line: the milliseconds since the run started, the event
// name, then the fields in alphabetical order.
func (r *Recorder) Event(event string, fields map[string]any) {
	if r == nil {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, `{"t":%d,"event":%q`, time.Since(r.start).Milliseconds(), event)
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v, err := json.Marshal(fields[k])
		if err != nil {
			v, _ = json.Marshal(fmt.Sprint(fields[k]))
		}
		fmt.Fprintf(&b, ",%q:%s", k, v)
	}
	b.WriteString("}\n")
	line := b.String()

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.secrets {
		line = strings.ReplaceAll(line, s.escaped, "[redacted "+s.label+"]")
	}
	r.f.WriteString(line)
}

// Close finishes the transcript.
func (r *Recorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}

// Clip shortens s to at most max bytes and says how much it left out.
func Clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 { // don't split a UTF-8 character
		cut--
	}
	return fmt.Sprintf("%s…[%d more bytes]", s[:cut], len(s)-cut)
}
