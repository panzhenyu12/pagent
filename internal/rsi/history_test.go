package rsi

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConcurrentHistoryWritersCannotBothClaimFirstUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	results := make(chan error, 2)
	for _, id := range []string{"first", "second"} {
		go func(id string) { results <- Record(path, Entry{ID: id}, 0) }(id)
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatal(a, b)
	}
	entries, err := History(path)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
}

func TestHistoryRejectsDamagedInput(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ledger")
	if _, err := History(p); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if Record(p, Entry{}, 0) == nil {
		t.Fatal("missing ID")
	}
	for _, bad := range []string{`{"id":"a"`, `{"id":"a","unknown":true}`, `{"id":"a"} {"id":"a"}`, `{}`} {
		if err := os.WriteFile(p, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if Record(p, Entry{ID: "next"}, 0) == nil {
			t.Fatal("accepted", bad)
		}
		data, err := os.ReadFile(p)
		if err != nil || string(data) != bad {
			t.Fatal("changed damaged ledger", err)
		}
	}
	if Record(filepath.Join(p, "history"), Entry{ID: "next"}, 0) == nil || Record(dir, Entry{ID: "next"}, 0) == nil {
		t.Fatal("invalid path")
	}
	e := Entry{ID: "invalid", Decision: Decision{ScoreFloor: math.NaN()}}
	if err := Record(filepath.Join(dir, "invalid"), e, 0); err == nil || !strings.Contains(err.Error(), "NaN") {
		t.Fatal(err)
	}
}
