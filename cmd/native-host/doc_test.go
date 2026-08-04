package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestDocCoversMessageTypes checks that every native messaging message type
// the host handles is described in doc.go. The host registers no flags --
// Chrome starts it and speaks to it over stdin and stdout -- so its message
// types are the surface that can drift from the documentation.
func TestDocCoversMessageTypes(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatal(err)
	}

	// Message types are dispatched by a switch on the message's Type field.
	re := regexp.MustCompile(`case "([a-z_]+)":`)
	seen := make(map[string]bool)
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		seen[m[1]] = true
	}
	if len(seen) == 0 {
		t.Fatal("no message types found; the scanner is broken")
	}

	var missing []string
	for name := range seen {
		if !strings.Contains(string(doc), name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("doc.go does not document %d message types:\n\t%s",
			len(missing), strings.Join(missing, "\n\t"))
	}
}
