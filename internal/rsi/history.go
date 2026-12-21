package rsi

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func readHistory(r io.Reader) ([]Entry, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var history []Entry
	seen := map[string]bool{}
	for {
		var e Entry
		if err := dec.Decode(&e); err == io.EOF {
			return history, nil
		} else if err != nil {
			return nil, err
		}
		if e.ID == "" || seen[e.ID] {
			return nil, fmt.Errorf("empty or repeated history id")
		}
		seen[e.ID] = true
		history = append(history, e)
	}
}

func History(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readHistory(f)
}

// Recheck the version under lock to avoid two simultaneous first-use credits.
func Record(path string, e Entry, version int) error {
	if e.ID == "" {
		return fmt.Errorf("history id required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	prior, err := readHistory(f)
	if err != nil {
		return err
	}
	if len(prior) != version {
		return fmt.Errorf("history changed during adjudication")
	}
	for _, p := range prior {
		if p.ID == e.ID {
			return fmt.Errorf("repeated history id %s", e.ID)
		}
	}
	if err := json.NewEncoder(f).Encode(e); err != nil {
		return err
	}
	return f.Sync()
}
