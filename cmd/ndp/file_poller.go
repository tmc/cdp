package main

import (
	"os"
	"sync"
	"time"
)

// filePoller polls watched file paths for modification time or size changes
// without requiring OS file-descriptor watch handles.
type filePoller struct {
	interval time.Duration
	mu       sync.Mutex
	files    map[string]fileStamp
	events   chan string
	stop     chan struct{}
	once     sync.Once
}

type fileStamp struct {
	modTime time.Time
	size    int64
}

func newFilePoller(interval time.Duration) *filePoller {
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	p := &filePoller{
		interval: interval,
		files:    make(map[string]fileStamp),
		events:   make(chan string, 16),
		stop:     make(chan struct{}),
	}
	go p.loop()
	return p
}

func (p *filePoller) Add(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.files[path] = fileStamp{modTime: info.ModTime(), size: info.Size()}
	p.mu.Unlock()
	return nil
}

func (p *filePoller) Events() <-chan string {
	return p.events
}

func (p *filePoller) Close() {
	p.once.Do(func() {
		close(p.stop)
	})
}

func (p *filePoller) loop() {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	defer close(p.events)

	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			p.pollOnce()
		}
	}
}

func (p *filePoller) pollOnce() {
	p.mu.Lock()
	var changed []string
	for path, prev := range p.files {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		cur := fileStamp{modTime: info.ModTime(), size: info.Size()}
		if cur.size != prev.size || !cur.modTime.Equal(prev.modTime) {
			p.files[path] = cur
			changed = append(changed, path)
		}
	}
	p.mu.Unlock()

	for _, path := range changed {
		select {
		case p.events <- path:
		case <-p.stop:
			return
		}
	}
}
