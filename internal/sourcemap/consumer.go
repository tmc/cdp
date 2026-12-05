package sourcemap

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
)

// Consumer decodes a Source Map v3 file and maps generated locations back to
// original source locations.
type Consumer struct {
	sourceRoot string
	sources    []string
	names      []string
	lines      [][]mappingEntry // indexed by 0-based generated line
}

type mappingEntry struct {
	genCol    int
	sourceIdx int
	origLine  int // 0-based
	origCol   int // 0-based
	nameIdx   int // -1 if none
}

// Parse parses a Source Map v3 JSON document. mapURL is used to resolve
// relative source paths when non-empty.
func Parse(mapURL string, data []byte) (*Consumer, error) {
	var raw struct {
		Version    int      `json:"version"`
		SourceRoot string   `json:"sourceRoot"`
		Sources    []string `json:"sources"`
		Names      []string `json:"names"`
		Mappings   string   `json:"mappings"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse sourcemap: %w", err)
	}
	if raw.Version != 3 {
		return nil, fmt.Errorf("parse sourcemap: unsupported version %d", raw.Version)
	}

	c := &Consumer{
		sourceRoot: raw.SourceRoot,
		sources:    resolveSources(mapURL, raw.SourceRoot, raw.Sources),
		names:      raw.Names,
	}
	if err := c.decodeMappings(raw.Mappings); err != nil {
		return nil, err
	}
	return c, nil
}

// Source maps a 1-based generated line and 1-based (or 0-based) generated column
// to the original source file, symbol name, 1-based original line, and 1-based
// original column.
func (c *Consumer) Source(genLine, genCol int) (source, name string, line, col int, ok bool) {
	lineIdx := genLine - 1
	if lineIdx < 0 || lineIdx >= len(c.lines) {
		return "", "", 0, 0, false
	}
	entries := c.lines[lineIdx]
	if len(entries) == 0 {
		return "", "", 0, 0, false
	}
	// Find the greatest entry with entry.genCol <= genCol.
	i := sort.Search(len(entries), func(i int) bool {
		return entries[i].genCol > genCol
	})
	if i == 0 {
		return "", "", 0, 0, false
	}
	e := entries[i-1]
	if e.sourceIdx < 0 || e.sourceIdx >= len(c.sources) {
		return "", "", 0, 0, false
	}
	if e.nameIdx >= 0 && e.nameIdx < len(c.names) {
		name = c.names[e.nameIdx]
	}
	return c.sources[e.sourceIdx], name, e.origLine + 1, e.origCol + 1, true
}

func (c *Consumer) decodeMappings(mappings string) error {
	rawLines := strings.Split(mappings, ";")
	c.lines = make([][]mappingEntry, len(rawLines))

	var sourceIdx, origLine, origCol, nameIdx int
	for lineIdx, rawLine := range rawLines {
		if rawLine == "" {
			continue
		}
		var genCol int
		segments := strings.Split(rawLine, ",")
		entries := make([]mappingEntry, 0, len(segments))
		for _, seg := range segments {
			if seg == "" {
				continue
			}
			var fields [5]int
			n := 0
			for s := seg; len(s) > 0 && n < len(fields); {
				v, consumed := DecodeVLQ(s)
				if consumed == 0 {
					return fmt.Errorf("parse sourcemap: invalid VLQ at line %d", lineIdx+1)
				}
				fields[n] = v
				n++
				s = s[consumed:]
			}
			genCol += fields[0]
			if n < 4 {
				// 1-field segment has generated column only; no original source.
				entries = append(entries, mappingEntry{
					genCol:    genCol,
					sourceIdx: -1,
					nameIdx:   -1,
				})
				continue
			}
			sourceIdx += fields[1]
			origLine += fields[2]
			origCol += fields[3]
			ni := -1
			if n >= 5 {
				nameIdx += fields[4]
				ni = nameIdx
			}
			entries = append(entries, mappingEntry{
				genCol:    genCol,
				sourceIdx: sourceIdx,
				origLine:  origLine,
				origCol:   origCol,
				nameIdx:   ni,
			})
		}
		c.lines[lineIdx] = entries
	}
	return nil
}

func resolveSources(mapURL, sourceRoot string, sources []string) []string {
	out := make([]string, len(sources))
	var baseURL *url.URL
	if mapURL != "" {
		if u, err := url.Parse(mapURL); err == nil && u.Scheme != "" {
			baseURL = u
		}
	}
	for i, src := range sources {
		if sourceRoot != "" && !strings.HasPrefix(src, "/") && !strings.Contains(src, "://") {
			src = strings.TrimRight(sourceRoot, "/") + "/" + src
		}
		if baseURL != nil && !strings.Contains(src, "://") {
			if rel, err := url.Parse(src); err == nil {
				src = baseURL.ResolveReference(rel).String()
			}
		} else if sourceRoot == "" && mapURL != "" && !strings.Contains(src, "://") && !strings.HasPrefix(src, "/") && !strings.Contains(mapURL, "://") {
			src = path.Join(path.Dir(mapURL), src)
		}
		out[i] = src
	}
	return out
}
