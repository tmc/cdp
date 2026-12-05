package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFilePollerDetectsWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.js")
	if err := os.WriteFile(path, []byte("console.log(1);\n"), 0644); err != nil {
		t.Fatal(err)
	}

	p := newFilePoller(20 * time.Millisecond)
	defer p.Close()

	if err := p.Add(path); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := os.WriteFile(path, []byte("console.log(222);\n"), 0644); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-p.Events():
		if got != path {
			t.Fatalf("event path = %q, want %q", got, path)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for file change event")
	}
}
