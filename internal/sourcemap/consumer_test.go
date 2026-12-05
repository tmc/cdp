package sourcemap

import (
	"testing"
)

func TestConsumerRoundTrip(t *testing.T) {
	data, err := GenerateV3(
		"bundle.js",
		[]string{"src/app.ts"},
		[]string{"const x = 1;\nfunction greet() { return x; }\n"},
		[]Mapping{
			{GeneratedLine: 0, GeneratedCol: 0, SourceIdx: 0, OriginalLine: 0, OriginalCol: 0, NameIdx: -1},
			{GeneratedLine: 1, GeneratedCol: 4, SourceIdx: 0, OriginalLine: 1, OriginalCol: 9, NameIdx: 0},
		},
		[]string{"greet"},
	)
	if err != nil {
		t.Fatalf("GenerateV3: %v", err)
	}

	c, err := Parse("https://example.com/static/bundle.js.map", data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	src, name, line, col, ok := c.Source(1, 0)
	if !ok {
		t.Fatal("Source(1, 0) returned ok=false")
	}
	if src != "https://example.com/static/src/app.ts" || name != "" || line != 1 || col != 1 {
		t.Errorf("Source(1, 0) = (%q, %q, %d, %d), want (https://example.com/static/src/app.ts, \"\", 1, 1)", src, name, line, col)
	}

	src, name, line, col, ok = c.Source(2, 6)
	if !ok {
		t.Fatal("Source(2, 6) returned ok=false")
	}
	if src != "https://example.com/static/src/app.ts" || name != "greet" || line != 2 || col != 10 {
		t.Errorf("Source(2, 6) = (%q, %q, %d, %d), want (https://example.com/static/src/app.ts, greet, 2, 10)", src, name, line, col)
	}

	if _, _, _, _, ok := c.Source(99, 0); ok {
		t.Error("Source(99, 0) unexpectedly returned ok=true")
	}
}

func TestParseRejectsUnsupportedVersion(t *testing.T) {
	if _, err := Parse("", []byte(`{"version":2,"sources":[],"mappings":""}`)); err == nil {
		t.Fatal("expected error for version 2")
	}
}
